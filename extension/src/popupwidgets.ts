// Shared zero-dependency ARIA widget controllers for the extension popup:
// tablist with roving tabindex + arrow-key navigation, container-scoped chip groups,
// and disclosure button/panel toggles.

export interface TablistOptions {
  tabs: Iterable<HTMLButtonElement>;
  panels: Iterable<HTMLElement>;
  onSelect?: (tabName: string, tab: HTMLButtonElement) => void;
}

export interface TablistController {
  activate: (tabName: string, options?: { focus?: boolean }) => boolean;
  getActiveTab: () => string | null;
}

function tabNameOf(tab: HTMLButtonElement): string {
  return tab.dataset?.tab ?? tab.getAttribute("data-tab") ?? "";
}

function panelIdOf(tab: HTMLButtonElement, tabName: string): string {
  return tab.getAttribute("aria-controls") || (tabName ? `tab-${tabName}` : "");
}

/**
 * Bind an ARIA tablist with automatic activation on click and keyboard navigation
 * (ArrowLeft, ArrowRight, Home, End), keeping `.active`, `aria-selected`, and
 * roving `tabindex` synchronized across all tabs and tabpanels.
 */
export function bindTablist(options: TablistOptions): TablistController {
  const tabList = Array.from(options.tabs);
  const panelList = Array.from(options.panels);

  const syncDom = (activeBtn: HTMLButtonElement): void => {
    const target = tabNameOf(activeBtn);
    const controls = panelIdOf(activeBtn, target);
    for (const tab of tabList) {
      const selected = tab === activeBtn;
      tab.classList.toggle("active", selected);
      tab.setAttribute("aria-selected", selected ? "true" : "false");
      tab.setAttribute("tabindex", selected ? "0" : "-1");
    }
    for (const pane of panelList) {
      pane.classList.toggle("active", pane.id === controls);
    }
  };

  const activateButton = (btn: HTMLButtonElement, focus: boolean): boolean => {
    const target = tabNameOf(btn);
    if (!target) return false;
    options.onSelect?.(target, btn);
    syncDom(btn);
    if (focus) btn.focus();
    return true;
  };

  // Normalize initial roving tabindex without firing onSelect.
  if (tabList.length > 0) {
    const initial =
      tabList.find(t => t.getAttribute("aria-selected") === "true" || t.classList.contains("active")) ??
      tabList[0]!;
    syncDom(initial);
  }

  tabList.forEach((btn, index) => {
    btn.addEventListener("click", () => {
      activateButton(btn, false);
    });

    btn.addEventListener("keydown", (event: KeyboardEvent) => {
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      if (tabList.length === 0) return;

      let nextIndex = -1;
      switch (event.key) {
        case "ArrowRight":
          nextIndex = (index + 1) % tabList.length;
          break;
        case "ArrowLeft":
          nextIndex = (index - 1 + tabList.length) % tabList.length;
          break;
        case "Home":
          nextIndex = 0;
          break;
        case "End":
          nextIndex = tabList.length - 1;
          break;
        default:
          return;
      }

      const nextBtn = tabList[nextIndex];
      if (!nextBtn) return;
      event.preventDefault();
      activateButton(nextBtn, true);
    });
  });

  return {
    activate(tabName: string, activateOptions?: { focus?: boolean }): boolean {
      const match = tabList.find(t => tabNameOf(t) === tabName);
      if (!match) return false;
      return activateButton(match, activateOptions?.focus === true);
    },
    getActiveTab(): string | null {
      const active = tabList.find(t => t.getAttribute("aria-selected") === "true" || t.classList.contains("active"));
      return active ? tabNameOf(active) || null : null;
    },
  };
}

export interface ChipGroupState {
  value: string;
  toggles: Record<string, boolean>;
}

export interface ChipGroupOptions {
  /** Container element that scopes all chip queries. */
  container: ParentNode | null;
  /** Selector for mutually-exclusive single-select chips within `container`. */
  singleSelector?: string;
  /** Attribute storing each single-select chip's value (e.g. `"data-filter"` or `"data-min"`). */
  valueAttr?: string;
  /** Fallback value when resetting or when no single-select chip is active. */
  defaultValue?: string;
  /** Optional selector for independent toggle chips within `container`. */
  toggleSelector?: string;
  /** Called after a user click updates chip state. */
  onChange?: (state: ChipGroupState) => void;
}

export interface ChipGroupController {
  setValue: (value: string) => void;
  getValue: () => string;
  setToggle: (idOrSelector: string, pressed: boolean) => void;
  getToggle: (idOrSelector: string) => boolean;
  reset: () => void;
}

function setChipPressed(chip: HTMLButtonElement, pressed: boolean): void {
  chip.classList.toggle("active", pressed);
  chip.setAttribute("aria-pressed", pressed ? "true" : "false");
}

function isChipPressed(chip: HTMLButtonElement): boolean {
  const attr = chip.getAttribute("aria-pressed");
  if (attr === "true") return true;
  if (attr === "false") return false;
  return chip.classList.contains("active");
}

function toggleKeyOf(chip: HTMLButtonElement): string {
  return chip.id || chip.getAttribute("id") || "";
}

/**
 * Bind a container-scoped chip group supporting single-select chips and optional
 * independent toggle chips, keeping `.active` and `aria-pressed` synchronized.
 */
export function bindChipGroup(options: ChipGroupOptions): ChipGroupController {
  const valueAttr = options.valueAttr ?? "data-value";
  const defaultValue = options.defaultValue ?? "";
  const container = options.container;

  const singles =
    container && options.singleSelector
      ? Array.from(container.querySelectorAll<HTMLButtonElement>(options.singleSelector))
      : [];
  const toggles =
    container && options.toggleSelector
      ? Array.from(container.querySelectorAll<HTMLButtonElement>(options.toggleSelector))
      : [];

  const readState = (): ChipGroupState => {
    const active = singles.find(isChipPressed);
    const value = active?.getAttribute(valueAttr) ?? defaultValue;
    const toggleMap: Record<string, boolean> = {};
    for (const chip of toggles) {
      const key = toggleKeyOf(chip);
      if (key) toggleMap[key] = isChipPressed(chip);
    }
    return { value, toggles: toggleMap };
  };

  const setValue = (value: string): void => {
    for (const chip of singles) {
      setChipPressed(chip, (chip.getAttribute(valueAttr) ?? "") === value);
    }
  };

  const findToggle = (idOrSelector: string): HTMLButtonElement | undefined => {
    const normalized = idOrSelector.startsWith("#") ? idOrSelector.slice(1) : idOrSelector;
    return toggles.find(chip => toggleKeyOf(chip) === normalized);
  };

  const setToggle = (idOrSelector: string, pressed: boolean): void => {
    const chip = findToggle(idOrSelector);
    if (chip) setChipPressed(chip, pressed);
  };

  const getToggle = (idOrSelector: string): boolean => {
    const chip = findToggle(idOrSelector);
    return chip ? isChipPressed(chip) : false;
  };

  // Normalize initial ARIA pressed state on bound chips.
  if (singles.length > 0) {
    const initial = singles.find(isChipPressed) ?? singles.find(c => (c.getAttribute(valueAttr) ?? "") === defaultValue) ?? singles[0]!;
    for (const chip of singles) setChipPressed(chip, chip === initial);
  }
  for (const chip of toggles) {
    setChipPressed(chip, isChipPressed(chip));
  }

  for (const chip of singles) {
    chip.addEventListener("click", () => {
      const val = chip.getAttribute(valueAttr) ?? defaultValue;
      setValue(val);
      options.onChange?.(readState());
    });
  }

  for (const chip of toggles) {
    chip.addEventListener("click", () => {
      setChipPressed(chip, !isChipPressed(chip));
      options.onChange?.(readState());
    });
  }

  return {
    setValue,
    getValue: () => readState().value,
    setToggle,
    getToggle,
    reset(): void {
      setValue(defaultValue);
      for (const chip of toggles) setChipPressed(chip, false);
    },
  };
}

export interface DisclosureOptions {
  button: HTMLButtonElement;
  panel: HTMLElement;
  expandedLabel?: string;
  collapsedLabel?: string;
  expandedDisplay?: string;
}

export interface DisclosureController {
  setExpanded: (expanded: boolean) => void;
  isExpanded: () => boolean;
  toggle: () => boolean;
  reset: () => void;
  destroy: () => void;
}

const disclosureCleanups = new WeakMap<HTMLButtonElement, () => void>();

/**
 * Bind a disclosure button to its controlled panel, synchronizing `aria-expanded`,
 * `aria-controls`, panel display, and button label. Re-binding the same button
 * cleanly replaces the previous listener.
 */
export function bindDisclosure(options: DisclosureOptions): DisclosureController {
  const { button, panel, expandedLabel, collapsedLabel } = options;
  const expandedDisplay = options.expandedDisplay ?? "block";

  disclosureCleanups.get(button)?.();

  const panelId = panel.id || panel.getAttribute("id") || "";
  if (panelId && !button.getAttribute("aria-controls")) {
    button.setAttribute("aria-controls", panelId);
  }

  let expanded = false;

  const setExpanded = (next: boolean): void => {
    expanded = next;
    button.setAttribute("aria-expanded", expanded ? "true" : "false");
    panel.style.display = expanded ? expandedDisplay : "none";
    if (expanded && expandedLabel !== undefined) {
      button.textContent = expandedLabel;
    } else if (!expanded && collapsedLabel !== undefined) {
      button.textContent = collapsedLabel;
    }
  };

  const toggle = (): boolean => {
    setExpanded(!expanded);
    return expanded;
  };

  const onClick = (): void => {
    toggle();
  };

  const destroy = (): void => {
    button.removeEventListener("click", onClick);
    if (disclosureCleanups.get(button) === destroy) {
      disclosureCleanups.delete(button);
    }
  };

  setExpanded(false);
  button.addEventListener("click", onClick);
  disclosureCleanups.set(button, destroy);

  return {
    setExpanded,
    isExpanded: () => expanded,
    toggle,
    reset: () => setExpanded(false),
    destroy,
  };
}
