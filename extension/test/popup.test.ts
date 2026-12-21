import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { isHttpUrl, openButton, titleElement } from "../src/joblink";

describe("popup.html home page UI and UX structure", () => {
  const popupHtmlPath = join(import.meta.dir, "../static/popup.html");
  const html = readFileSync(popupHtmlPath, "utf-8");

  test("contains all required navigation tabs with Home & Fill as default active tab", () => {
    expect(html).toContain('data-tab="page"');
    expect(html).toContain('data-tab="scraper"');
    expect(html).toContain('data-tab="basics"');
    expect(html).toContain('data-tab="answers"');
    expect(html).toContain('data-tab="settings"');
    expect(html).toContain('Home &amp; Fill');
  });

  test("contains the Home tab pane with tab-page id", () => {
    expect(html).toContain('id="tab-page"');
  });

  // From #441: one baseline select rule; no select carries its own inline style.
  test("defines a unified base select rule and no <select> has an inline style", () => {
    const style = html.slice(html.indexOf("<style>"), html.indexOf("</style>"));
    expect(style).toMatch(/\n  select\s*\{[^}]*font-size:\s*12px;[^}]*padding:\s*5px 8px;[^}]*border-radius:\s*6px;/);
    expect(style).toMatch(/\n  select:focus\s*\{[^}]*border-color:\s*var\(--accent-text\)/);
    const tags = [...html.matchAll(/<select\b[^>]*>/gi)].map(m => m[0]);
    expect(tags.length).toBeGreaterThanOrEqual(2);
    for (const tag of tags) expect(tag).not.toMatch(/\bstyle\s*=/i);
    expect(html).toContain('<select id="sort-answers">');
    expect(html).toContain('<select id="autofill-provider" aria-describedby="autofill-provider-desc"></select>');
  });

  test("contains all form readiness meter components and metric cards", () => {
    expect(html).toContain('id="meter-card"');
    expect(html).toContain('id="meter-percent"');
    expect(html).toContain('id="meter-subtitle"');
    expect(html).toContain('id="bar-ok"');
    expect(html).toContain('id="bar-rev"');
    expect(html).toContain('id="bar-unk"');
    expect(html).toContain('id="stat-ok"');
    expect(html).toContain('id="stat-rev"');
    expect(html).toContain('id="stat-unk"');
  });

  test("contains hero CTA button and secondary actions with required IDs", () => {
    expect(html).toContain('id="fill"');
    expect(html).toContain('id="save"');
    expect(html).toContain('id="clear-marks"');
    expect(html).toContain('id="overwrite"');
    expect(html).toContain('id="typeahead"');
    expect(html).toContain('id="typecity"');
    expect(html).toContain('⌥⇧F');
  });

  test("contains resume attachment card and controls", () => {
    expect(html).toContain('id="resume"');
    expect(html).toContain('id="resume-name"');
    expect(html).toContain('<button type="button" id="resume-pick"');
    expect(html).toContain('id="resume-view"');
    expect(html).toContain('id="resume-status"');
    expect(html).toContain('id="resume-remove"');
  });

  test("contains job details and portal cards", () => {
    expect(html).toContain('id="portal-card"');
    expect(html).toContain('id="portal-icon"');
    expect(html).toContain('id="portal-name"');
    expect(html).toContain('id="portal-step"');
    expect(html).toContain('id="portal-tips"');

    expect(html).toContain('id="job-details-card"');
    expect(html).toContain('id="job-title-text"');
    expect(html).toContain('id="job-company-text"');
    expect(html).toContain('id="copy-job-details"');
    expect(html).toContain('id="copy-job-title"');
    expect(html).toContain('id="copy-job-desc"');
    expect(html).toContain('id="job-desc-snippet"');
  });

  test("contains relevance and audit checklist cards", () => {
    expect(html).toContain('id="relevance-card"');
    expect(html).toContain('id="rel-score-badge"');
    expect(html).toContain('id="rel-score-bar-fill"');
    expect(html).toContain('id="rel-fit-label"');
    expect(html).toContain('id="rel-workplace"');
    expect(html).toContain('id="rel-skills-row"');
    expect(html).toContain('id="rel-dealbreaker"');

    expect(html).toContain('id="missed-card"');
    expect(html).toContain('id="missed-count-badge"');
    expect(html).toContain('id="missed-list"');
  });

  test("contains coverage, frames, empty guide, and notification elements", () => {
    expect(html).toContain('id="home-empty-card"');
    expect(html).toContain('id="btn-goto-scraper"');
    expect(html).toContain('id="btn-goto-basics"');
    expect(html).toContain('id="btn-empty-rescan"');
    expect(html).toContain('id="applied"');
    expect(html).toContain('id="applied-text"');
    expect(html).toContain('id="applied-yes"');
    expect(html).toContain('id="applied-no"');
    expect(html).toContain('id="status"');
    expect(html).toContain('id="framebox"');
    expect(html).toContain('id="frames"');
    expect(html).toContain('id="coverage"');
    expect(html).toContain('id="coverage-note"');
    expect(html).toContain("never what you typed");
    expect(html).toContain('id="unknown"');
    expect(html).toContain('id="toast"');
  });

  test("contains header re-scan button and header right container", () => {
    expect(html).toContain('id="btn-rescan"');
    expect(html).toContain('class="header-right"');
    expect(html).toContain('class="rescan-icon"');
    expect(html).toContain('Re-scan current tab (⌥⇧R)');
  });

  test("contains meter bar elements for ok, rev, and unk readiness segments", () => {
    expect(html).toContain('id="bar-ok" class="bar-ok"');
    expect(html).toContain('id="bar-rev" class="bar-rev"');
    expect(html).toContain('id="bar-unk" class="bar-unk"');
  });

  test("contains global [hidden] rule preventing element display leaks", () => {
    expect(html).toContain('[hidden] { display: none !important; }');
  });

  test("orders the nine Home sections in canonical DOM order with meter-card and fill-options inside form-view", () => {
    const orderedIds = [
      "status",
      "applied",
      "portal-card",
      "form-view",
      "resume",
      "home-empty-card",
      "missed-card",
      "job-area",
      "form-extra",
    ];
    const positions = orderedIds.map(id => html.indexOf(`id="${id}"`));
    for (let i = 0; i < positions.length; i++) {
      expect(positions[i]).toBeGreaterThan(-1);
      if (i > 0) expect(positions[i]!).toBeGreaterThan(positions[i - 1]!);
    }

    const formViewStart = html.indexOf('id="form-view"');
    const resumeStart = html.indexOf('id="resume"');
    const meterCardPos = html.indexOf('id="meter-card"');
    const fillOptionsPos = html.indexOf('id="fill-options"');
    expect(meterCardPos).toBeGreaterThan(formViewStart);
    expect(fillOptionsPos).toBeGreaterThan(meterCardPos);
    expect(fillOptionsPos).toBeLessThan(resumeStart);
  });

  test("live regions, toast cleanup, and dynamic decorative emojis follow a11y requirements", () => {
    const popupTsPath = join(import.meta.dir, "../src/popup.ts");
    const ts = readFileSync(popupTsPath, "utf-8");

    // #toast and #basic-status declare atomic polite status live regions
    expect(html).toContain('id="toast" class="toast" role="status" aria-live="polite" aria-atomic="true"');
    expect(html).toContain('id="basic-status" class="muted" role="status" aria-live="polite" aria-atomic="true"');

    // toast() clears textContent on hide so repeated messages re-announce
    const toastFn = ts.slice(ts.indexOf("function toast("), ts.indexOf("function flashCopied("));
    expect(toastFn).toContain('el.textContent = ""');
    expect(toastFn).toContain("requestAnimationFrame");

    // Dynamic decorative emojis are rendered inside aria-hidden="true" spans via iconSpan()
    expect(ts).toContain('function iconSpan(symbol: string)');
    expect(ts).toContain('s.setAttribute("aria-hidden", "true")');
    for (const emoji of ["🏢", "🌐", "🏡", "📍", "💰", "⛔", "❌", "⚠️"]) {
      expect(ts).toContain(`"${emoji}"`);
    }
    expect(ts).not.toMatch(/textContent\s*=\s*`[^`]*\p{Extended_Pictographic}/u);
  });

  test("renders #modal-edit and #modal-add as native <dialog> elements with accessible titles and close buttons", () => {
    expect(html).toContain('<dialog id="modal-edit" class="modal-overlay" aria-modal="true" aria-labelledby="modal-edit-title">');
    expect(html).toContain('<span id="modal-edit-title">Edit Answer</span>');
    expect(html).toContain('id="modal-edit-close" type="button" class="modal-close" aria-label="Close Edit Answer dialog"');

    expect(html).toContain('<dialog id="modal-add" class="modal-overlay" aria-modal="true" aria-labelledby="modal-add-title">');
    expect(html).toContain('<span id="modal-add-title">Add Saved Answer</span>');
    expect(html).toContain('id="modal-add-close" type="button" class="modal-close" aria-label="Close Add Saved Answer dialog"');

    expect(html).toContain('id="modal-confirm-close" class="modal-close" aria-label="Close"');
    expect(html).toContain("dialog.modal-overlay::backdrop");
  });

  test("enforces 24px --target-min token, styles vault passphrase and privacy link, and drops dead quota bar", () => {
    expect(html).toContain("--target-min: 24px;");
    for (const sel of [
      /\.check-row\s*\{[^}]*min-height:\s*var\(--target-min\)/,
      /\.fill-options summary\s*\{[^}]*min-height:\s*var\(--target-min\)/,
      /\.jobsite-disclosure summary\s*\{[^}]*min-height:\s*var\(--target-min\)/,
      /\.link-btn\s*\{[^}]*min-width:\s*var\(--target-min\)[^}]*min-height:\s*var\(--target-min\)/,
      /\.native-host-link\s*\{[^}]*min-height:\s*var\(--target-min\)/,
      /\.support-link\s*\{[^}]*min-height:\s*var\(--target-min\)/,
      /\.inline-error-dismiss\s*\{[^}]*min-width:\s*var\(--target-min\)[^}]*min-height:\s*var\(--target-min\)/,
      /\.modal-close\s*\{[^}]*min-width:\s*var\(--target-min\)[^}]*min-height:\s*var\(--target-min\)/,
      /\.answer-actions\s*\{[^}]*gap:\s*var\(--s1\)/,
      /#vault-passphrase\s*\{[^}]*background:\s*var\(--bg\)[^}]*border:\s*1px solid var\(--border-control\)/,
      /\.policy-link\s*\{[^}]*min-height:\s*var\(--target-min\)[^}]*color:\s*var\(--accent-text\)[^}]*text-decoration:\s*underline/,
    ]) {
      expect(html).toMatch(sel);
    }
    expect(html).toContain('<input type="password" id="vault-passphrase" autocomplete="off" required aria-required="true" aria-describedby="vault-desc vault-passphrase-hint" placeholder="At least 8 characters">');
    expect(html).toContain('<a id="privacy-policy-link" class="policy-link"');
    expect(html).not.toContain("quota-bar-track");
    expect(html).not.toContain('id="quota-fill"');
  });
});

describe("a scraped job's link in the popup", () => {
  /** Just enough of a document to build the elements: plain objects that record what was set. */
  const doc = {
    createElement: (tag: string) => {
      const attrs = new Map<string, string>();
      return {
        tagName: tag.toUpperCase(),
        textContent: "",
        className: "",
        href: undefined,
        target: undefined,
        onclick: null,
        setAttribute: (k: string, v: string) => { attrs.set(k, v); },
        getAttribute: (k: string) => attrs.get(k) ?? null,
      };
    },
  } as unknown as Pick<Document, "createElement">;

  test("an http(s) link gets an anchor and an Open button that opens it", () => {
    const a = titleElement(doc, "Backend Engineer", "https://acme.com/jobs/1");
    expect(a.tagName).toBe("A");
    expect((a as HTMLAnchorElement).href).toBe("https://acme.com/jobs/1");
    expect((a as HTMLAnchorElement).rel).toBe("noopener noreferrer");
    const opened: unknown[][] = [];
    const b = openButton(doc, "https://acme.com/jobs/1", (...args) => opened.push(args), "Backend Engineer at Acme")!;
    expect(b.textContent).toBe("Open role");
    expect(b.getAttribute("aria-label")).toBe("Open role: Backend Engineer at Acme");
    b.onclick!(new Event("click") as MouseEvent);
    expect(opened).toEqual([["https://acme.com/jobs/1", "_blank", "noopener,noreferrer"]]);
  });

  test("an empty or non-http(s) url gets no anchor and no Open button", () => {
    for (const url of ["", "javascript:alert(1)", "  JaVaScRiPt:alert(1)", "data:text/html,x", "file:///etc/hosts", "/relative", "not a url", "   "]) {
      const t = titleElement(doc, "Backend Engineer", url);
      expect(t.tagName).toBe("SPAN");
      expect((t as unknown as { href?: string }).href).toBeUndefined();
      expect(t.textContent).toBe("Backend Engineer");
      expect(openButton(doc, url, () => { throw new Error("must not open"); })).toBeNull();
      expect(isHttpUrl(url)).toBe(false);
    }
    expect(isHttpUrl(undefined)).toBe(false);
    expect(isHttpUrl(7)).toBe(false);
  });
});

describe("popup ARIA and keyboard accessibility", () => {
  const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");
  const script = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf-8");

  test("all 5 tabs declare unique ids and roving tabindex, and a single <main> wraps all 5 <section role=tabpanel> panels", () => {
    const mainMatches = [...html.matchAll(/<main\b[^>]*>/g)];
    expect(mainMatches.length).toBe(1);
    expect(mainMatches[0]![0]).not.toMatch(/\brole\s*=/i);

    const mainOpenEnd = mainMatches[0]!.index! + mainMatches[0]![0].length;
    const mainClose = html.indexOf("</main>", mainOpenEnd);
    expect(mainClose).toBeGreaterThan(mainOpenEnd);
    const mainBody = html.slice(mainOpenEnd, mainClose);

    const tabMatches = [...html.matchAll(/<button\b[^>]*class="tab-btn[^"]*"[^>]*>/g)];
    expect(tabMatches.length).toBe(5);

    const seenIds = new Set<string>();
    const expected = [
      { tab: "page", panel: "tab-page", active: true },
      { tab: "scraper", panel: "tab-scraper", active: false },
      { tab: "basics", panel: "tab-basics", active: false },
      { tab: "answers", panel: "tab-answers", active: false },
      { tab: "settings", panel: "tab-settings", active: false },
    ];

    for (let i = 0; i < expected.length; i++) {
      const tag = tabMatches[i]![0];
      const spec = expected[i]!;
      const idMatch = /\bid="([^"]+)"/.exec(tag);
      expect(idMatch).not.toBeNull();
      const tabId = idMatch![1]!;
      expect(seenIds.has(tabId)).toBe(false);
      seenIds.add(tabId);

      expect(tag).toContain(`data-tab="${spec.tab}"`);
      expect(tag).toContain('role="tab"');
      expect(tag).toContain(`aria-controls="${spec.panel}"`);
      expect(tag).toContain(`aria-selected="${spec.active ? "true" : "false"}"`);
      expect(tag).toContain(`tabindex="${spec.active ? "0" : "-1"}"`);

      const panelRegex = new RegExp(`<section\\b[^>]*id="${spec.panel}"[^>]*>`);
      const panelMatch = panelRegex.exec(mainBody);
      expect(panelMatch).not.toBeNull();
      const panelTag = panelMatch![0];
      expect(panelTag).toContain('class="tab-pane');
      expect(panelTag).toContain('role="tabpanel"');
      expect(panelTag).toContain(`aria-labelledby="${tabId}"`);
    }
  });

  test("#tab-answers chips row exposes group role, label, type=button, and aria-pressed", () => {
    const answersStart = html.indexOf('id="tab-answers"');
    const settingsStart = html.indexOf('id="tab-settings"');
    const answersPane = html.slice(answersStart, settingsStart);

    expect(answersPane).toContain('<div class="chips-row" role="group" aria-label="Answer categories">');

    const chipMatches = [...answersPane.matchAll(/<button\b[^>]*class="chip-btn[^"]*"[^>]*>/g)];
    expect(chipMatches.length).toBe(5);
    for (const m of chipMatches) {
      const tag = m[0];
      expect(tag).toContain('type="button"');
      if (tag.includes('data-filter="all"')) {
        expect(tag).toContain('aria-pressed="true"');
      } else {
        expect(tag).toContain('aria-pressed="false"');
      }
    }
  });

  test("#toggle-job-desc declares type=button, aria-expanded=false, and aria-controls=job-desc-full", () => {
    const match = /<button\b[^>]*id="toggle-job-desc"[^>]*>/.exec(html);
    expect(match).not.toBeNull();
    const tag = match![0];
    expect(tag).toContain('type="button"');
    expect(tag).toContain('aria-expanded="false"');
    expect(tag).toContain('aria-controls="job-desc-full"');
  });

  test("popup.ts manages roving tabindex, arrow/Home/End tab keys, scoped Answers chips, and job-desc aria-expanded", () => {
    const initTabsStart = script.indexOf("function initTabs(): void");
    const initTabsEnd = script.indexOf("let scrapedJobs:", initTabsStart);
    const initTabsSrc = script.slice(initTabsStart, initTabsEnd);

    expect(initTabsSrc).toContain('setAttribute("tabindex"');
    expect(initTabsSrc).toContain('"ArrowRight"');
    expect(initTabsSrc).toContain('"ArrowLeft"');
    expect(initTabsSrc).toContain('"Home"');
    expect(initTabsSrc).toContain('"End"');
    expect(initTabsSrc).toContain(".focus()");
    expect(initTabsSrc).toContain('"#tab-answers .chip-btn"');
    expect(initTabsSrc).not.toContain('querySelectorAll<HTMLButtonElement>(".chip-btn")');
    expect(initTabsSrc).toContain('setAttribute("aria-pressed"');

    const renderJobStart = script.indexOf("function renderJobDetails(");
    const renderJobEnd = script.indexOf("function renderRelevance(", renderJobStart);
    const renderJobSrc = script.slice(renderJobStart, renderJobEnd);

    expect(renderJobSrc).toContain('toggleBtn.setAttribute("aria-expanded", "false")');
    expect(renderJobSrc).toContain('toggleBtn.setAttribute("aria-expanded", String(expanded))');
  });

  test("popup.ts gates Track and Save crawl outcomes on sendStatus via isCrawlSendOk so failed/partial sends never flash Sent or style status as ok", () => {
    expect(script).toContain("isCrawlSendOk");
    const trackStart = script.indexOf("trackBtn.onclick = async () => {");
    const trackEnd = script.indexOf("const openBtn =", trackStart);
    const trackSrc = script.slice(trackStart, trackEnd);
    expect(trackSrc).toContain("sendStatus?: CrawlSendStatus");
    expect(trackSrc).toContain("isCrawlSendOk(reply)");
    expect(trackSrc).toContain('status(r.ok ? `Vani: ${r.text}.` : r.text, r.ok ? "ok" : "error")');
    expect(trackSrc).toContain('if (r.ok) flashCopied(trackBtn, "Sent")');

    const saveStart = script.indexOf('if (isLinkedInHost(scrapedHost || host) && jobs.some(j => !j.description))');
    const saveEnd = script.indexOf("syncCrawlButtons(false);", saveStart);
    const saveSrc = script.slice(saveStart, saveEnd);
    expect(saveSrc).toContain("sendStatus?: CrawlSendStatus");
    expect(saveSrc).toContain("const ok = isCrawlSendOk(reply);");
    expect(saveSrc).toContain('status(ok ? `Vani: ${text}` : text, ok ? "ok" : "error")');
  });

  test("native-host connection callout renders in browser-only mode with setup link and fresh Retry connection button", () => {
    expect(html).toContain('id="native-host-banner"');
    expect(html).toContain('id="native-host-retry"');
    expect(html).toContain('id="native-host-setup-link"');
    expect(html).toContain('id="storage-connect-actions"');
    expect(html).toContain('id="storage-retry-connection"');
    expect(html).toContain('docs/ONBOARDING.md');
    // Between the tab bar and the panes, so every tab shows it; hidden until a bank read says browser-only.
    expect(html.indexOf('id="native-host-banner"')).toBeGreaterThan(html.indexOf('</nav>'));
    expect(html.indexOf('id="native-host-banner"')).toBeLessThan(html.indexOf('<main>'));
    expect(html).toMatch(/id="native-host-banner"[^>]*\shidden/);
    expect(script).toContain('const browserOnly = mode === "browser";');
    expect(script).toContain('nativeBanner.hidden = !browserOnly');
    expect(script).toContain('storageActions.hidden = !browserOnly');
    expect(script).toContain('await refresh({ fresh: true })');
    expect(script).toContain('type: "getBank", fresh: true');
  });

  test("repeated row buttons in #answers, #missed-list, and #scraper-list expose row-specific aria-labels and flashCopied announces via toast", () => {
    const flashSrc = script.slice(script.indexOf("function flashCopied("), script.indexOf("type Tone ="));
    expect(flashSrc).toContain("if (spoken) toast(spoken);");

    const updateRowSrc = script.slice(script.indexOf("function updateAnswerRow("), script.indexOf("function createAnswerRow("));
    expect(updateRowSrc).toContain('parts.copyBtn.setAttribute("aria-label", `Copy answer for ${a.key}`)');
    expect(updateRowSrc).toContain('parts.editBtn.setAttribute("aria-label", `Edit answer for ${a.key}`)');
    expect(updateRowSrc).toContain('parts.delBtn.setAttribute("aria-label", `Delete answer for ${a.key}`)');

    const missedSrc = script.slice(script.indexOf("function renderMissedChecklist("), script.indexOf("function readJobFilter("));
    expect(missedSrc).toContain('jump.setAttribute("aria-label", `Jump to ${m.label || m.description}`)');

    const cardSrc = script.slice(script.indexOf("function jobCard("), script.indexOf("function renderScraper("));
    expect(cardSrc).toContain('copyBtn.setAttribute("aria-label", `Copy details for ${jobContext}`)');
    expect(cardSrc).toContain('flashCopied(copyBtn, "Copied", `Copied details for ${jobContext}`)');
    expect(cardSrc).toContain('trackBtn.setAttribute("aria-label", `Track ${jobContext}`)');
    expect(cardSrc).toContain("openButton(document, j.url, (u, t, f) => window.open(u, t, f), jobContext)");
  });

  test("updateMeter sets dynamic aria-label on .meter-bar-track, renderRelevance updates aria-valuenow, and banners announce via shared announcer", () => {
    expect(html).toContain('id="live-announcer" class="sr-only" role="status" aria-live="polite" aria-atomic="true"');

    const meterSrc = script.slice(script.indexOf("function updateMeter("), script.indexOf("interface AnswerRowElements"));
    expect(meterSrc).toContain('document.querySelector<HTMLElement>(".meter-bar-track")');
    expect(meterSrc).toContain('meterTrack.setAttribute(');
    expect(meterSrc).toContain('"aria-label"');

    const relSrc = script.slice(script.indexOf("function renderRelevance("), script.indexOf("let submitReady ="));
    expect(relSrc).toContain('document.querySelector<HTMLElement>(".rel-score-bar-track")');
    expect(relSrc).toContain('scoreTrack.setAttribute("aria-valuenow", String(clampedScore))');

    const renderSrc = script.slice(script.indexOf("const browserOnly = mode === \"browser\";"), script.indexOf("const storageActions = $(\"#storage-connect-actions\");"));
    expect(renderSrc).toContain("announce(bannerAnnouncement)");

    const exportSrc = script.slice(script.indexOf('$("#export").onclick = async () =>'), script.indexOf('$("#import-btn").onclick ='));
    expect(exportSrc).toContain("announce(warning)");
  });

  test("scanTabExtended and renderMissedChecklist fail closed on frame RPC failures and visible error banners", () => {
    expect(script).toContain("aggregateTabAudit(r)");
    const missedSrc = script.slice(script.indexOf("function renderMissedChecklist("), script.indexOf("function readJobFilter("));
    expect(missedSrc).toContain("const bannerCount = audit?.errorBanners?.length ?? 0;");
    expect(missedSrc).toContain("const failedFrames = audit?.failedFrames ?? 0;");
    expect(missedSrc).toContain("submitReady = Boolean(audit && audit.isReadyToSubmit && audit.missedCount === 0 && bannerCount === 0 && failedFrames === 0);");
    expect(missedSrc).toContain("did not answer; readiness is incomplete.");
    expect(missedSrc).toContain("for (const b of audit.errorBanners ?? [])");

  });
});
