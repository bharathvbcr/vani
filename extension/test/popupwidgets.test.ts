import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { bindChipGroup, bindDisclosure, bindTablist } from "../src/popupwidgets";

interface MockKeyEvent {
  key: string;
  altKey?: boolean;
  ctrlKey?: boolean;
  metaKey?: boolean;
  shiftKey?: boolean;
  defaultPrevented: boolean;
  preventDefault: () => void;
}

class MockElement {
  id = "";
  textContent = "";
  style: Record<string, string> = {};
  dataset: Record<string, string> = {};
  attrs = new Map<string, string>();
  classes = new Set<string>();
  listeners = new Map<string, Array<(ev: unknown) => void>>();
  children: MockElement[] = [];
  focusedCount = 0;

  constructor(
    public tagName: string,
    init?: { id?: string; classes?: string[]; attrs?: Record<string, string>; text?: string },
  ) {
    if (init?.id) {
      this.id = init.id;
      this.attrs.set("id", init.id);
    }
    if (init?.classes) {
      for (const c of init.classes) this.classes.add(c);
    }
    if (init?.attrs) {
      for (const [k, v] of Object.entries(init.attrs)) {
        this.setAttribute(k, v);
      }
    }
    if (init?.text !== undefined) this.textContent = init.text;
  }

  classList = {
    add: (...names: string[]) => { for (const n of names) this.classes.add(n); },
    remove: (...names: string[]) => { for (const n of names) this.classes.delete(n); },
    contains: (name: string) => this.classes.has(name),
    toggle: (name: string, force?: boolean) => {
      const next = force === undefined ? !this.classes.has(name) : force;
      if (next) this.classes.add(name);
      else this.classes.delete(name);
      return next;
    },
  };

  setAttribute(name: string, value: string): void {
    this.attrs.set(name, String(value));
    if (name === "id") this.id = String(value);
    if (name.startsWith("data-")) {
      const camel = name.slice(5).replace(/-([a-z])/g, (_, ch: string) => ch.toUpperCase());
      this.dataset[camel] = String(value);
    }
  }

  getAttribute(name: string): string | null {
    return this.attrs.get(name) ?? null;
  }

  addEventListener(type: string, fn: (ev: unknown) => void): void {
    const list = this.listeners.get(type) ?? [];
    list.push(fn);
    this.listeners.set(type, list);
  }

  removeEventListener(type: string, fn: (ev: unknown) => void): void {
    const list = this.listeners.get(type);
    if (!list) return;
    this.listeners.set(type, list.filter(item => item !== fn));
  }

  append(...nodes: MockElement[]): void {
    this.children.push(...nodes);
  }

  focus(): void {
    this.focusedCount++;
  }

  click(): void {
    for (const fn of [...(this.listeners.get("click") ?? [])]) {
      fn({ type: "click", target: this });
    }
  }

  pressKey(
    key: string,
    mods?: { altKey?: boolean; ctrlKey?: boolean; metaKey?: boolean; shiftKey?: boolean },
  ): MockKeyEvent {
    const ev: MockKeyEvent = {
      key,
      altKey: mods?.altKey ?? false,
      ctrlKey: mods?.ctrlKey ?? false,
      metaKey: mods?.metaKey ?? false,
      shiftKey: mods?.shiftKey ?? false,
      defaultPrevented: false,
      preventDefault() { this.defaultPrevented = true; },
    };
    for (const fn of [...(this.listeners.get("keydown") ?? [])]) {
      fn(ev);
    }
    return ev;
  }

  matchesSelector(sel: string): boolean {
    const idMatch = sel.match(/#([\w-]+)/);
    if (idMatch && this.id !== idMatch[1]) return false;
    for (const m of sel.matchAll(/\.([\w-]+)/g)) {
      if (!this.classes.has(m[1]!)) return false;
    }
    for (const m of sel.matchAll(/\[([\w-]+)(?:="([^"]*)")?\]/g)) {
      const val = this.getAttribute(m[1]!);
      if (m[2] === undefined) {
        if (val === null) return false;
      } else if (val !== m[2]) {
        return false;
      }
    }
    return true;
  }

  querySelectorAll<T = MockElement>(sel: string): T[] {
    const out: MockElement[] = [];
    const walk = (node: MockElement): void => {
      for (const child of node.children) {
        if (child.matchesSelector(sel)) out.push(child);
        walk(child);
      }
    };
    walk(this);
    return out as unknown as T[];
  }
}

function makeTabFixture() {
  const names = ["page", "scraper", "basics", "answers", "settings"] as const;
  const tabs = names.map((name, i) =>
    new MockElement("button", {
      id: `tab-btn-${name}`,
      classes: i === 0 ? ["tab-btn", "active"] : ["tab-btn"],
      attrs: {
        "data-tab": name,
        role: "tab",
        "aria-selected": i === 0 ? "true" : "false",
        "aria-controls": `tab-${name}`,
        tabindex: i === 0 ? "0" : "-1",
      },
    }),
  );
  const panels = names.map((name, i) =>
    new MockElement(i === 0 ? "main" : "section", {
      id: `tab-${name}`,
      classes: i === 0 ? ["tab-pane", "active"] : ["tab-pane"],
      attrs: {
        role: "tabpanel",
        "aria-labelledby": `tab-btn-${name}`,
      },
    }),
  );
  return { names, tabs, panels };
}

describe("bindTablist", () => {
  test("supports click activation and roving tabindex synchronization", () => {
    const { tabs, panels } = makeTabFixture();
    const selected: string[] = [];
    const ctrl = bindTablist({
      tabs: tabs as unknown as HTMLButtonElement[],
      panels: panels as unknown as HTMLElement[],
      onSelect: name => selected.push(name),
    });

    expect(ctrl.getActiveTab()).toBe("page");
    expect(tabs.map(t => t.getAttribute("tabindex"))).toEqual(["0", "-1", "-1", "-1", "-1"]);

    tabs[2]!.click();
    expect(ctrl.getActiveTab()).toBe("basics");
    expect(selected).toEqual(["basics"]);
    expect(tabs.map(t => t.getAttribute("aria-selected"))).toEqual(["false", "false", "true", "false", "false"]);
    expect(tabs.map(t => t.getAttribute("tabindex"))).toEqual(["-1", "-1", "0", "-1", "-1"]);
    expect(tabs.map(t => t.classList.contains("active"))).toEqual([false, false, true, false, false]);
    expect(panels.map(p => p.classList.contains("active"))).toEqual([false, false, true, false, false]);
  });

  test("supports ArrowRight, ArrowLeft (with wrap), Home, and End keyboard navigation with focus", () => {
    const { tabs, panels } = makeTabFixture();
    const selected: string[] = [];
    const ctrl = bindTablist({
      tabs: tabs as unknown as HTMLButtonElement[],
      panels: panels as unknown as HTMLElement[],
      onSelect: name => selected.push(name),
    });

    // ArrowRight from Home -> Jobs
    const e1 = tabs[0]!.pressKey("ArrowRight");
    expect(e1.defaultPrevented).toBe(true);
    expect(ctrl.getActiveTab()).toBe("scraper");
    expect(tabs[1]!.focusedCount).toBe(1);
    expect(tabs[1]!.getAttribute("tabindex")).toBe("0");
    expect(tabs[0]!.getAttribute("tabindex")).toBe("-1");
    expect(panels[1]!.classList.contains("active")).toBe(true);

    // End -> Settings
    const e2 = tabs[1]!.pressKey("End");
    expect(e2.defaultPrevented).toBe(true);
    expect(ctrl.getActiveTab()).toBe("settings");
    expect(tabs[4]!.focusedCount).toBe(1);
    expect(panels[4]!.classList.contains("active")).toBe(true);

    // ArrowRight wraps from Settings -> Home
    const e3 = tabs[4]!.pressKey("ArrowRight");
    expect(e3.defaultPrevented).toBe(true);
    expect(ctrl.getActiveTab()).toBe("page");
    expect(tabs[0]!.focusedCount).toBe(1);

    // ArrowLeft wraps from Home -> Settings
    const e4 = tabs[0]!.pressKey("ArrowLeft");
    expect(e4.defaultPrevented).toBe(true);
    expect(ctrl.getActiveTab()).toBe("settings");
    expect(tabs[4]!.focusedCount).toBe(2);

    // Home -> Home
    const e5 = tabs[4]!.pressKey("Home");
    expect(e5.defaultPrevented).toBe(true);
    expect(ctrl.getActiveTab()).toBe("page");
    expect(tabs[0]!.focusedCount).toBe(2);

    expect(selected).toEqual(["scraper", "settings", "page", "settings", "page"]);
  });

  test("ignores modifier keys and unrelated keys without preventing default", () => {
    const { tabs, panels } = makeTabFixture();
    const ctrl = bindTablist({
      tabs: tabs as unknown as HTMLButtonElement[],
      panels: panels as unknown as HTMLElement[],
    });

    expect(tabs[0]!.pressKey("ArrowRight", { altKey: true }).defaultPrevented).toBe(false);
    expect(tabs[0]!.pressKey("ArrowRight", { ctrlKey: true }).defaultPrevented).toBe(false);
    expect(tabs[0]!.pressKey("ArrowRight", { metaKey: true }).defaultPrevented).toBe(false);
    expect(tabs[0]!.pressKey("Tab").defaultPrevented).toBe(false);
    expect(ctrl.getActiveTab()).toBe("page");
  });

  test("programmatic activate() updates roving tabindex and triggers dirty Basics save hook", () => {
    const { tabs, panels } = makeTabFixture();
    let basicsTyped = true;
    let savedBasics = 0;
    const ctrl = bindTablist({
      tabs: tabs as unknown as HTMLButtonElement[],
      panels: panels as unknown as HTMLElement[],
      onSelect: target => {
        if (basicsTyped && target !== "basics") {
          savedBasics++;
          basicsTyped = false;
        }
      },
    });

    expect(ctrl.activate("basics")).toBe(true);
    expect(savedBasics).toBe(0);
    expect(tabs[2]!.getAttribute("tabindex")).toBe("0");

    expect(ctrl.activate("answers")).toBe(true);
    expect(savedBasics).toBe(1);
    expect(ctrl.getActiveTab()).toBe("answers");
    expect(tabs[3]!.getAttribute("aria-selected")).toBe("true");
    expect(tabs[3]!.getAttribute("tabindex")).toBe("0");
    expect(tabs[2]!.getAttribute("tabindex")).toBe("-1");
    expect(panels[3]!.classList.contains("active")).toBe(true);
    expect(ctrl.activate("nonexistent")).toBe(false);
  });

  test("handles empty tablists safely", () => {
    const ctrl = bindTablist({ tabs: [], panels: [] });
    expect(ctrl.getActiveTab()).toBeNull();
    expect(ctrl.activate("page")).toBe(false);
  });
});

describe("bindChipGroup", () => {
  function makeChipFixtures() {
    const scraperRow = new MockElement("div", { classes: ["chips-row"] });
    const score0 = new MockElement("button", { classes: ["chip-btn", "active"], attrs: { "data-min": "0", "aria-pressed": "true" }, text: "All" });
    const score50 = new MockElement("button", { classes: ["chip-btn"], attrs: { "data-min": "50", "aria-pressed": "false" }, text: "50%+" });
    const score70 = new MockElement("button", { classes: ["chip-btn"], attrs: { "data-min": "70", "aria-pressed": "false" }, text: "70%+" });
    const score85 = new MockElement("button", { classes: ["chip-btn"], attrs: { "data-min": "85", "aria-pressed": "false" }, text: "85%+" });
    const remote = new MockElement("button", { id: "scraper-remote-only", classes: ["chip-btn"], attrs: { "aria-pressed": "false" }, text: "Remote" });
    scraperRow.append(score0, score50, score70, score85, remote);

    const answersRow = new MockElement("div", { classes: ["chips-row"] });
    const ansAll = new MockElement("button", { classes: ["chip-btn", "active"], attrs: { "data-filter": "all", "aria-pressed": "true" }, text: "All" });
    const ansContact = new MockElement("button", { classes: ["chip-btn"], attrs: { "data-filter": "contact", "aria-pressed": "false" }, text: "Contact" });
    const ansWork = new MockElement("button", { classes: ["chip-btn"], attrs: { "data-filter": "work", "aria-pressed": "false" }, text: "Work" });
    const ansReview = new MockElement("button", { classes: ["chip-btn"], attrs: { "data-filter": "review", "aria-pressed": "false" }, text: "Needs Review" });
    const ansSelfId = new MockElement("button", { classes: ["chip-btn"], attrs: { "data-filter": "self_id", "aria-pressed": "false" }, text: "Self-ID" });
    answersRow.append(ansAll, ansContact, ansWork, ansReview, ansSelfId);

    return {
      scraperRow,
      scoreChips: [score0, score50, score70, score85],
      remote,
      answersRow,
      answerChips: [ansAll, ansContact, ansWork, ansReview, ansSelfId],
    };
  }

  test("clicking Answers chips keeps Jobs score and Remote chips completely untouched", () => {
    const f = makeChipFixtures();
    let answersFilter = "all";
    let scraperChanges = 0;

    const scraperCtrl = bindChipGroup({
      container: f.scraperRow as unknown as ParentNode,
      singleSelector: ".chip-btn[data-min]",
      valueAttr: "data-min",
      defaultValue: "0",
      toggleSelector: "#scraper-remote-only",
      onChange: () => { scraperChanges++; },
    });

    const answersCtrl = bindChipGroup({
      container: f.answersRow as unknown as ParentNode,
      singleSelector: ".chip-btn[data-filter]",
      valueAttr: "data-filter",
      defaultValue: "all",
      onChange: ({ value }) => { answersFilter = value; },
    });

    // User sets 70%+ and Remote in Jobs tab
    f.scoreChips[2]!.click();
    f.remote.click();
    expect(scraperCtrl.getValue()).toBe("70");
    expect(scraperCtrl.getToggle("scraper-remote-only")).toBe(true);
    expect(f.scoreChips[2]!.classList.contains("active")).toBe(true);
    expect(f.scoreChips[2]!.getAttribute("aria-pressed")).toBe("true");
    expect(f.remote.classList.contains("active")).toBe(true);
    expect(f.remote.getAttribute("aria-pressed")).toBe("true");
    expect(scraperChanges).toBe(2);

    // User clicks Work and then Self-ID in Answers tab
    f.answerChips[2]!.click();
    expect(answersFilter).toBe("work");
    expect(answersCtrl.getValue()).toBe("work");
    expect(f.answerChips.map(c => c.getAttribute("aria-pressed"))).toEqual(["false", "false", "true", "false", "false"]);
    expect(f.answerChips.map(c => c.classList.contains("active"))).toEqual([false, false, true, false, false]);

    f.answerChips[4]!.click();
    expect(answersFilter).toBe("self_id");

    // Jobs tab chips MUST remain unchanged (readJobFilter contract)
    expect(scraperCtrl.getValue()).toBe("70");
    expect(scraperCtrl.getToggle("#scraper-remote-only")).toBe(true);
    expect(f.scoreChips.map(c => c.classList.contains("active"))).toEqual([false, false, true, false]);
    expect(f.scoreChips.map(c => c.getAttribute("aria-pressed"))).toEqual(["false", "false", "true", "false"]);
    expect(f.remote.classList.contains("active")).toBe(true);
    expect(f.remote.getAttribute("aria-pressed")).toBe("true");
    expect(scraperChanges).toBe(2);
  });

  test("reset() restores default single-select value and clears toggle chips", () => {
    const f = makeChipFixtures();
    const scraperCtrl = bindChipGroup({
      container: f.scraperRow as unknown as ParentNode,
      singleSelector: ".chip-btn[data-min]",
      valueAttr: "data-min",
      defaultValue: "0",
      toggleSelector: "#scraper-remote-only",
    });

    scraperCtrl.setValue("85");
    scraperCtrl.setToggle("#scraper-remote-only", true);
    expect(scraperCtrl.getValue()).toBe("85");
    expect(scraperCtrl.getToggle("scraper-remote-only")).toBe(true);

    scraperCtrl.reset();
    expect(scraperCtrl.getValue()).toBe("0");
    expect(scraperCtrl.getToggle("scraper-remote-only")).toBe(false);
    expect(f.scoreChips[0]!.classList.contains("active")).toBe(true);
    expect(f.scoreChips[0]!.getAttribute("aria-pressed")).toBe("true");
    expect(f.scoreChips[3]!.classList.contains("active")).toBe(false);
    expect(f.scoreChips[3]!.getAttribute("aria-pressed")).toBe("false");
    expect(f.remote.classList.contains("active")).toBe(false);
    expect(f.remote.getAttribute("aria-pressed")).toBe("false");
  });

  test("handles null container safely", () => {
    const ctrl = bindChipGroup({
      container: null,
      singleSelector: ".chip-btn",
      valueAttr: "data-filter",
      defaultValue: "all",
    });
    expect(ctrl.getValue()).toBe("all");
    expect(ctrl.getToggle("remote")).toBe(false);
    ctrl.setValue("work");
    ctrl.reset();
    expect(ctrl.getValue()).toBe("all");
  });
});

describe("bindDisclosure", () => {
  test("syncs aria-expanded, aria-controls, display, and label on toggle and reset", () => {
    const btn = new MockElement("button", { id: "toggle-job-desc" });
    const panel = new MockElement("div", { id: "job-desc-full" });

    const ctrl = bindDisclosure({
      button: btn as unknown as HTMLButtonElement,
      panel: panel as unknown as HTMLElement,
      expandedLabel: "Hide description \u25b4",
      collapsedLabel: "Show full description \u25be",
    });

    expect(ctrl.isExpanded()).toBe(false);
    expect(btn.getAttribute("aria-expanded")).toBe("false");
    expect(btn.getAttribute("aria-controls")).toBe("job-desc-full");
    expect(panel.style.display).toBe("none");
    expect(btn.textContent).toBe("Show full description \u25be");

    btn.click();
    expect(ctrl.isExpanded()).toBe(true);
    expect(btn.getAttribute("aria-expanded")).toBe("true");
    expect(panel.style.display).toBe("block");
    expect(btn.textContent).toBe("Hide description \u25b4");

    // Re-render / shorter job resets collapsed state cleanly
    ctrl.reset();
    expect(ctrl.isExpanded()).toBe(false);
    expect(btn.getAttribute("aria-expanded")).toBe("false");
    expect(panel.style.display).toBe("none");
    expect(btn.textContent).toBe("Show full description \u25be");
  });

  test("re-binding the same button replaces the previous listener without duplicate toggles", () => {
    const btn = new MockElement("button", { id: "toggle-job-desc" });
    const panel = new MockElement("div", { id: "job-desc-full" });

    bindDisclosure({
      button: btn as unknown as HTMLButtonElement,
      panel: panel as unknown as HTMLElement,
    });
    const second = bindDisclosure({
      button: btn as unknown as HTMLButtonElement,
      panel: panel as unknown as HTMLElement,
    });

    btn.click();
    expect(second.isExpanded()).toBe(true);
    expect(btn.getAttribute("aria-expanded")).toBe("true");
    expect(panel.style.display).toBe("block");
  });
});

describe("popup.html ARIA markup and popup.ts scoping", () => {
  const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");
  const popupTs = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf-8");

  test("all 5 tabs have unique ids and roving tabindex, and all 5 tabpanels have role and aria-labelledby", () => {
    const expectedTabs = [
      { tab: "page", active: true },
      { tab: "scraper", active: false },
      { tab: "basics", active: false },
      { tab: "answers", active: false },
      { tab: "settings", active: false },
    ];

    for (const { tab, active } of expectedTabs) {
      const btnMatch = html.match(new RegExp(`<button[^>]*data-tab="${tab}"[^>]*>`));
      expect(btnMatch).not.toBeNull();
      const btnTag = btnMatch![0];
      expect(btnTag).toContain(`id="tab-btn-${tab}"`);
      expect(btnTag).toContain('role="tab"');
      expect(btnTag).toContain(`aria-controls="tab-${tab}"`);
      expect(btnTag).toContain(`aria-selected="${active ? "true" : "false"}"`);
      expect(btnTag).toContain(`tabindex="${active ? "0" : "-1"}"`);

      const paneMatch = html.match(new RegExp(`<(?:main|section)[^>]*id="tab-${tab}"[^>]*>`));
      expect(paneMatch).not.toBeNull();
      const paneTag = paneMatch![0];
      expect(paneTag).toContain('role="tabpanel"');
      expect(paneTag).toContain(`aria-labelledby="tab-btn-${tab}"`);
    }
  });

  test("#tab-answers .chips-row exposes role=group, aria-label, type=button, and aria-pressed", () => {
    const start = html.indexOf('id="tab-answers"');
    const end = html.indexOf('id="tab-settings"');
    const answersPane = html.slice(start, end);

    expect(answersPane).toContain('<div class="chips-row" role="group" aria-label="Answer categories">');
    const chips = [...answersPane.matchAll(/<button[^>]*data-filter="([^"]+)"[^>]*>/g)];
    expect(chips.map(m => m[1])).toEqual(["all", "contact", "work", "review", "self_id"]);
    for (const m of chips) {
      expect(m[0]).toContain('type="button"');
      expect(m[0]).toContain(`aria-pressed="${m[1] === "all" ? "true" : "false"}"`);
    }
  });

  test("#toggle-job-desc exposes type=button, aria-expanded=false, and aria-controls=job-desc-full", () => {
    const match = html.match(/<button[^>]*id="toggle-job-desc"[^>]*>/);
    expect(match).not.toBeNull();
    const tag = match![0];
    expect(tag).toContain('type="button"');
    expect(tag).toContain('aria-expanded="false"');
    expect(tag).toContain('aria-controls="job-desc-full"');
  });

  test("popup.ts does not query .chip-btn globally across tabs", () => {
    expect(popupTs).not.toMatch(/document\.querySelectorAll(?:<[^>]+>)?\(\s*["']\.chip-btn["']\s*\)/);
    expect(popupTs).toContain("bindTablist(");
    expect(popupTs).toContain("bindChipGroup(");
    expect(popupTs).toContain("bindDisclosure(");
  });
});
