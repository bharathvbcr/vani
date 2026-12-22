import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// Static accessibility guard for extension/static/popup.html:
// Every visible form control (<input>, <select>, <textarea>) must have an accessible name
// via <label for>, a single-control wrapping <label>, aria-label, or aria-labelledby,
// and no <label> may wrap more than one interactive element.
const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");

function getAttr(tag: string, name: string): string | null {
  const m = tag.match(new RegExp(`\\b${name}\\s*=\\s*(?:"([^"]*)"|'([^']*)')`, "i"));
  return m ? (m[1] ?? m[2] ?? "") : null;
}

function hasBoolAttr(tag: string, name: string): boolean {
  return new RegExp(`\\b${name}(?=[\\s/>=]|$)`, "i").test(tag);
}

function stripTagsToText(fragment: string): string {
  return fragment
    .replace(/<svg\b[\s\S]*?<\/svg>/gi, "")
    .replace(/<[^>]+>/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

function isHiddenControl(tag: string): boolean {
  const type = getAttr(tag, "type")?.toLowerCase();
  if (type === "hidden") return true;
  if (hasBoolAttr(tag, "hidden")) return true;
  if (getAttr(tag, "aria-hidden")?.toLowerCase() === "true") return true;
  const style = getAttr(tag, "style") ?? "";
  if (/\bdisplay\s*:\s*none\b/i.test(style)) return true;
  return false;
}

interface LabelIssue {
  kind: "unlabeled-control" | "multi-control-label" | "orphan-label-for";
  detail: string;
}

/**
 * Scans HTML markup for form control labeling and <label> nesting violations.
 */
function auditFormLabels(markup: string): LabelIssue[] {
  const issues: LabelIssue[] = [];
  const body = markup.includes("<body") ? markup.slice(markup.indexOf("<body")) : markup;
  const clean = body.replace(/<!--[\s\S]*?-->/g, "");

  // Collect all element IDs in the document for validating `for` and `aria-labelledby`.
  const allIds = new Set<string>();
  for (const m of clean.matchAll(/\bid\s*=\s*(?:"([^"]+)"|'([^']+)')/gi)) {
    const id = m[1] ?? m[2];
    if (id) allIds.add(id);
  }

  // Inspect every <label>...</label> block.
  const explicitLabels = new Map<string, string>();
  const wrappedControlOffsets = new Set<number>();

  for (const m of clean.matchAll(/<label\b([^>]*)>([\s\S]*?)<\/label>/gi)) {
    const attrs = m[1] ?? "";
    const inner = m[2] ?? "";
    const labelStart = m.index ?? 0;
    const innerStart = labelStart + m[0].indexOf(">") + 1;
    const labelText = stripTagsToText(inner);
    const forId = getAttr(`<label ${attrs}>`, "for")?.trim() ?? "";

    // Count all interactive descendants inside <label> (including hidden file inputs + buttons).
    const interactive = [...inner.matchAll(/<(input|select|textarea|button)\b[^>]*>/gi)];
    if (interactive.length > 1) {
      issues.push({
        kind: "multi-control-label",
        detail: `<label> wraps ${interactive.length} interactive elements: ${interactive.map(x => x[0]).join(", ")}`,
      });
    }

    if (forId) {
      if (!allIds.has(forId)) {
        issues.push({
          kind: "orphan-label-for",
          detail: `<label for="${forId}"> references non-existent id`,
        });
      } else if (labelText.length > 0) {
        explicitLabels.set(forId, labelText);
      }
    }

    if (interactive.length === 1 && labelText.length > 0) {
      const ctrl = interactive[0]!;
      const tagName = ctrl[1]!.toLowerCase();
      if (tagName === "input" || tagName === "select" || tagName === "textarea") {
        wrappedControlOffsets.add(innerStart + (ctrl.index ?? 0));
      }
    }
  }

  // Check every visible <input>, <select>, and <textarea>.
  for (const m of clean.matchAll(/<(input|select|textarea)\b[^>]*>/gi)) {
    const tag = m[0];
    const offset = m.index ?? 0;
    if (isHiddenControl(tag)) continue;

    const id = getAttr(tag, "id")?.trim() ?? "";
    const ariaLabel = getAttr(tag, "aria-label")?.trim() ?? "";
    const ariaLabelledBy = getAttr(tag, "aria-labelledby")?.trim() ?? "";

    const hasExplicitLabel = id.length > 0 && explicitLabels.has(id);
    const hasWrappingLabel = wrappedControlOffsets.has(offset);
    const hasAriaLabel = ariaLabel.length > 0;
    const hasAriaLabelledBy =
      ariaLabelledBy.length > 0 &&
      ariaLabelledBy.split(/\s+/).some(ref => allIds.has(ref));

    if (!hasExplicitLabel && !hasWrappingLabel && !hasAriaLabel && !hasAriaLabelledBy) {
      issues.push({
        kind: "unlabeled-control",
        detail: `Unlabeled control: ${tag}`,
      });
    }
  }

  return issues;
}

describe("popup.html semantic form labeling", () => {
  test("every visible input, select, and textarea has a valid accessible name and no label wraps multiple interactive controls", () => {
    expect(auditFormLabels(html)).toEqual([]);
  });

  test("settings checkboxes use block <label class=\"setting-title\" for=\"...\"> and aria-describedby", () => {
    expect(html).toMatch(/\.setting-title\s*\{[^}]*\bdisplay\s*:\s*block\s*;/);

    expect(html).toContain('<label class="setting-title" for="disabled">Disable on this site</label>');
    expect(html).toContain('id="disabled-desc"');
    expect(html).toMatch(/<input\b[^>]*\bid="disabled"[^>]*\baria-describedby="disabled-desc"/);

    expect(html).toContain('<label class="setting-title" for="selfid">Voluntary Self-ID answers</label>');
    expect(html).toContain('id="selfid-desc"');
    expect(html).toMatch(/<input\b[^>]*\bid="selfid"[^>]*\baria-describedby="selfid-desc"/);
  });

  test("answers filter and sort controls have visually hidden semantic labels and decorative icon is aria-hidden", () => {
    expect(html).toMatch(/\.sr-only\s*\{[^}]*\bposition\s*:\s*absolute\s*;/);
    expect(html).toContain('<span class="search-icon" aria-hidden="true">🔍</span>');
    expect(html).toContain('<label class="sr-only" for="filter">Filter saved answers</label>');
    expect(html).toContain('<label class="sr-only" for="sort-answers">Sort saved answers</label>');
  });

  test("edit and add modal labels explicitly reference their form controls with for", () => {
    expect(html).toContain('<label for="edit-key">Question Key</label>');
    expect(html).toContain('<label for="edit-value">Answer Value <span class="required-mark" aria-hidden="true">*</span></label>');
    expect(html).toContain('<label for="add-label">Question or Field Label <span class="required-mark" aria-hidden="true">*</span></label>');
    expect(html).toContain('<label for="add-value">Answer Value <span class="required-mark" aria-hidden="true">*</span></label>');
  });

  test("popup forms expose required attributes, persistent instructions, visible job search labels, and inline error alerts", () => {
    // AI review provider description link
    expect(html).toContain('<div id="autofill-provider-desc" class="setting-desc">');
    expect(html).toMatch(/<select\b[^>]*\bid="autofill-provider"[^>]*\baria-describedby="autofill-provider-desc"/);

    // Browser vault passphrase hint and attributes
    expect(html).toContain('<div id="vault-passphrase-hint" class="field-hint">At least 8 characters</div>');
    expect(html).toMatch(/<input\b[^>]*\bid="vault-passphrase"[^>]*\baria-required="true"[^>]*\baria-describedby="vault-desc vault-passphrase-hint"/);

    // Job site search visible labels and inline error region
    expect(html).toContain('<label for="jobsite-q">Job title or keywords <span class="required-mark" aria-hidden="true">*</span></label>');
    expect(html).toContain('<label for="jobsite-loc">Location (optional)</label>');
    expect(html).toMatch(/<input\b[^>]*\bid="jobsite-q"[^>]*\brequired\b[^>]*\baria-required="true"/);
    expect(html).toContain('<div id="jobsite-error" class="field-error" role="alert" hidden></div>');

    // Edit & Add modal required attributes and per-field inline error regions
    expect(html).toMatch(/<textarea\b[^>]*\bid="edit-value"[^>]*\brequired\b[^>]*\baria-required="true"/);
    expect(html).toMatch(/<input\b[^>]*\bid="add-label"[^>]*\brequired\b[^>]*\baria-required="true"/);
    expect(html).toMatch(/<textarea\b[^>]*\bid="add-value"[^>]*\brequired\b[^>]*\baria-required="true"/);
    expect(html).toContain('<div id="edit-value-error" class="field-error" role="alert" hidden></div>');
    expect(html).toContain('<div id="add-label-error" class="field-error" role="alert" hidden></div>');
    expect(html).toContain('<div id="add-value-error" class="field-error" role="alert" hidden></div>');
  });

  test("guard catches unlabeled inputs, selects, textareas, orphan labels, and multi-control labels", () => {
    const badMarkup = `<body>
      <input type="text" id="bare-input" placeholder="No label">
      <select id="bare-select"><option>A</option></select>
      <textarea id="bare-textarea"></textarea>
      <label for="missing-id">Orphan label</label>
      <label class="button"><input type="file" id="imp" style="display:none"><button type="button" id="imp-btn">Import</button></label>
      <input type="text" id="empty-aria" aria-label="   ">
      <label><input type="checkbox" id="textless-wrap"></label>
    </body>`;

    const issues = auditFormLabels(badMarkup);
    const kinds = issues.map(i => i.kind);
    expect(kinds.filter(k => k === "unlabeled-control").length).toBe(5);
    expect(kinds.filter(k => k === "orphan-label-for").length).toBe(1);
    expect(kinds.filter(k => k === "multi-control-label").length).toBe(1);
  });

  test("guard accepts valid aria-label, aria-labelledby, explicit for, single wrapping label, and hidden inputs", () => {
    const goodMarkup = `<body>
      <span id="lbl-1">First name</span>
      <input type="text" id="f1" aria-labelledby="lbl-1">
      <input type="search" id="f2" aria-label="Search items">
      <label for="f3">Sort</label>
      <select id="f3"><option>Recent</option></select>
      <label><input type="checkbox" id="f4"> Enable</label>
      <input type="hidden" id="csrf" value="abc">
      <input type="file" id="hidden-file" style="display:none;" aria-hidden="true">
    </body>`;

    expect(auditFormLabels(goodMarkup)).toEqual([]);
  });

  test("#answers table headers have scope=\"col\", dedicated live announcer is always mounted, and hidden banners omit live roles", () => {
    expect(html).toContain('<th scope="col">Question</th>');
    expect(html).toContain('<th scope="col">Answer</th>');
    expect(html).toContain('<th scope="col">Fills</th>');
    expect(html).toContain('<th scope="col">Actions</th>');

    // Dedicated always-mounted visually-hidden polite live announcer (no hidden attribute).
    const announcerMatch = html.match(/<[^>]+id="live-announcer"[^>]*>/);
    expect(announcerMatch, "missing #live-announcer").not.toBeNull();
    const announcerTag = announcerMatch![0];
    expect(getAttr(announcerTag, "class")).toContain("sr-only");
    expect(getAttr(announcerTag, "role")).toBe("status");
    expect(getAttr(announcerTag, "aria-live")).toBe("polite");
    expect(getAttr(announcerTag, "aria-atomic")).toBe("true");
    expect(hasBoolAttr(announcerTag, "hidden")).toBe(false);

    // Always-mounted status regions keep polite live attributes.
    for (const id of ["scraper-scope", "count"]) {
      const m = html.match(new RegExp(`<[^>]+\\bid="${id}"[^>]*>`));
      expect(m, `missing element #${id}`).not.toBeNull();
      const tag = m![0];
      expect(getAttr(tag, "role"), `#${id} role`).toBe("status");
      expect(getAttr(tag, "aria-live"), `#${id} aria-live`).toBe("polite");
      expect(getAttr(tag, "aria-atomic"), `#${id} aria-atomic`).toBe("true");
    }

    // Hidden-toggled visual banners must not carry role="status" or aria-live (announced via #live-announcer).
    for (const id of ["native-host-banner", "resume-status", "cover-status", "export-warning"]) {
      const m = html.match(new RegExp(`<[^>]+\\bid="${id}"[^>]*>`));
      expect(m, `missing element #${id}`).not.toBeNull();
      const tag = m![0];
      expect(getAttr(tag, "role"), `#${id} role`).toBeNull();
      expect(getAttr(tag, "aria-live"), `#${id} aria-live`).toBeNull();
    }
  });

  test("relevance bar exposes progressbar ARIA and summary cards expose named region landmarks", () => {
    const relTrackMatch = html.match(/<[^>]+class="[^"]*\brel-score-bar-track\b[^"]*"[^>]*>/);
    expect(relTrackMatch, "missing .rel-score-bar-track").not.toBeNull();
    const relTrack = relTrackMatch![0];
    expect(getAttr(relTrack, "role")).toBe("progressbar");
    expect(getAttr(relTrack, "aria-label")).toBe("Job relevance");
    expect(getAttr(relTrack, "aria-valuemin")).toBe("0");
    expect(getAttr(relTrack, "aria-valuemax")).toBe("100");
    expect(getAttr(relTrack, "aria-valuenow")).toBe("0");

    const appliedMatch = html.match(/<[^>]+id="applied"[^>]*>/);
    expect(appliedMatch, "missing #applied").not.toBeNull();
    expect(getAttr(appliedMatch![0], "role")).toBe("region");
    expect(getAttr(appliedMatch![0], "aria-labelledby")).toBe("applied-text");
    expect(html).toContain('id="applied-text"');

    const missedMatch = html.match(/<[^>]+id="missed-card"[^>]*>/);
    expect(missedMatch, "missing #missed-card").not.toBeNull();
    expect(getAttr(missedMatch![0], "role")).toBe("region");
    expect(getAttr(missedMatch![0], "aria-labelledby")).toBe("missed-card-title");
    expect(html).toMatch(/<h2\b[^>]*\bid="missed-card-title"[^>]*>/);
  });
});
