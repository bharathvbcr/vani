// Modular runtime-only interactive widget shims injected exclusively into HTTP responses
// served by extension/test/eval-runner.ts (committed HTML fixtures remain 100% script-free).
// Bounded delays keep all widget interactions well within eval-runner.ts STEP_MS and
// extension/src/wdupload.ts UPLOAD_CONFIRM_MS.

const COUNTRIES = ["United States", "Canada", "United Kingdom", "Germany", "India", "Australia"];

const GREENHOUSE_CATALOGS: Record<string, string[]> = {
  country: COUNTRIES,
  question_13562041008: ["Yes", "No"],
  question_13562044008: ["Yes", "No"],
  question_13562046008: ["Yes", "No"],
  question_13562047008: ["Yes", "No"],
  question_13562050008: ["Yes", "No"],
  question_13562052008: ["Yes", "No"],
  question_18371396008: ["I agree", "I do not agree"],
  question_18374425008: ["I agree", "I do not agree"],
  gender: ["Female", "Male", "Decline to self-identify"],
  hispanic_ethnicity: ["Yes", "No", "Decline to self-identify"],
  veteran_status: ["I am not a protected veteran", "I identify as one or more of the classifications of a protected veteran", "I don't wish to answer"],
};

const WORKDAY_PROMPT_CATALOGS: Record<string, { mode: "singleselect" | "multiselect"; items: Array<{ l: string; t: "leaf" | "category" }> }> = {
  source: {
    mode: "singleselect",
    items: [
      { l: "Example Social Media", t: "category" },
      { l: "Example Job Board", t: "leaf" },
      { l: "Example Careers Page", t: "leaf" },
    ],
  },
  skills: {
    mode: "multiselect",
    items: [
      { l: "Go", t: "leaf" },
      { l: "TypeScript", t: "leaf" },
      { l: "Python", t: "leaf" },
      { l: "Rust", t: "leaf" },
    ],
  },
  study: {
    mode: "singleselect",
    items: [
      { l: "Computer Science", t: "leaf" },
      { l: "Electrical Engineering", t: "leaf" },
      { l: "Mathematics", t: "leaf" },
    ],
  },
};

const WORKDAY_LISTBOX_CATALOGS: Record<string, string[]> = {
  "wd-country": COUNTRIES,
  "wd-degree": ["High School", "Bachelor's Degree", "Master's Degree", "Doctorate"],
  "wd-work-auth": ["Yes", "No"],
  "wd-spons": ["Yes", "No"],
  "wd-reloc": ["Yes", "No"],
  "wd-gender": ["Female", "Male", "Decline to self-identify"],
};

function esc(s: string): string {
  return s.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;");
}

function makeEl(html: string): HTMLElement {
  const t = document.createElement("template");
  t.innerHTML = html.trim();
  return t.content.firstElementChild as HTMLElement;
}

/** 1. Interactive ARIA radiogroups (e.g. Ashby visa sponsorship). */
function activateAriaRadiogroups(): void {
  for (const group of Array.from(document.querySelectorAll('[role="radiogroup"]'))) {
    const radios = Array.from(group.querySelectorAll('[role="radio"]'));
    for (const r of radios) {
      r.addEventListener("click", () => {
        for (const other of radios) {
          other.setAttribute("aria-checked", other === r ? "true" : "false");
        }
      });
    }
  }
}

/** 2. Interactive ARIA checkboxes ([role="checkbox"]). */
function activateAriaCheckboxes(): void {
  for (const cb of Array.from(document.querySelectorAll('[role="checkbox"]'))) {
    cb.addEventListener("click", () => {
      const next = cb.getAttribute("aria-checked") === "true" ? "false" : "true";
      cb.setAttribute("aria-checked", next);
      cb.dispatchEvent(new Event("change", { bubbles: true }));
    });
  }
}

/** 3. Interactive Ashby country combobox (#ashby-country + #ashby-country-list). */
function activateAshbyComboboxes(): void {
  const ashbyInput = document.getElementById("ashby-country") as HTMLInputElement | null;
  const ashbyList = document.getElementById("ashby-country-list");
  const ashbyVal = document.getElementById("ashby-country-value");
  if (!ashbyInput || !ashbyList) return;
  const renderAshby = (query: string) => {
    const q = (query || "").trim().toLowerCase();
    ashbyList.textContent = "";
    for (const c of COUNTRIES) {
      if (q && !c.toLowerCase().includes(q)) continue;
      const opt = document.createElement("div");
      opt.setAttribute("role", "option");
      opt.textContent = c;
      const pick = (e: Event) => {
        e.preventDefault();
        ashbyInput.value = c;
        if (ashbyVal) ashbyVal.textContent = c;
        ashbyList.hidden = true;
        ashbyInput.setAttribute("aria-expanded", "false");
        ashbyInput.dispatchEvent(new Event("input", { bubbles: true }));
        ashbyInput.dispatchEvent(new Event("change", { bubbles: true }));
      };
      opt.addEventListener("mousedown", pick);
      opt.addEventListener("click", pick);
      ashbyList.appendChild(opt);
    }
    ashbyList.hidden = false;
    ashbyInput.setAttribute("aria-expanded", "true");
  };
  ashbyInput.addEventListener("focus", () => renderAshby(ashbyInput.value));
  ashbyInput.addEventListener("click", () => renderAshby(ashbyInput.value));
  ashbyInput.addEventListener("input", () => renderAshby(ashbyInput.value));
}

/** 4. Interactive Greenhouse React-Select comboboxes inside .select-shell. */
function activateGreenhouseComboboxes(): void {
  const inputs = Array.from(document.querySelectorAll<HTMLInputElement>('.select-shell input[role="combobox"]'));
  for (const input of inputs) {
    const options = GREENHOUSE_CATALOGS[input.id];
    if (!options) continue;
    const shell = input.closest(".select-shell") || input.parentElement;
    const valContainer = shell ? shell.querySelector(".select__value-container") : null;
    const listId = `react-select-${input.id}-listbox`;
    let listEl = document.getElementById(listId);
    if (!listEl && shell) {
      listEl = document.createElement("div");
      listEl.id = listId;
      listEl.setAttribute("role", "listbox");
      listEl.hidden = true;
      shell.appendChild(listEl);
    }
    const renderGh = (query: string) => {
      if (!listEl) return;
      const q = (query || "").trim().toLowerCase();
      listEl.textContent = "";
      for (const c of options) {
        if (q && !c.toLowerCase().includes(q)) continue;
        const opt = document.createElement("div");
        opt.setAttribute("role", "option");
        opt.className = "select__option";
        opt.textContent = c;
        const pick = (e: Event) => {
          e.preventDefault();
          if (valContainer) {
            const ph = valContainer.querySelector<HTMLElement>(".select__placeholder");
            if (ph) ph.hidden = true;
            let sv = valContainer.querySelector<HTMLElement>(".select__single-value");
            if (!sv) {
              sv = document.createElement("div");
              sv.className = "select__single-value";
              valContainer.insertBefore(sv, valContainer.firstChild);
            }
            sv.textContent = c;
          }
          input.value = "";
          listEl!.hidden = true;
          input.setAttribute("aria-expanded", "false");
          input.dispatchEvent(new Event("change", { bubbles: true }));
        };
        opt.addEventListener("mousedown", pick);
        opt.addEventListener("click", pick);
        listEl.appendChild(opt);
      }
      listEl.hidden = false;
      input.setAttribute("aria-controls", listId);
      input.setAttribute("aria-expanded", "true");
    };
    input.addEventListener("focus", () => renderGh(input.value));
    input.addEventListener("click", () => renderGh(input.value));
    input.addEventListener("input", () => renderGh(input.value));
    input.addEventListener("keydown", (e: KeyboardEvent) => {
      if (e.key === "ArrowDown" || e.key === "Enter") renderGh(input.value);
    });
    const toggle = shell ? shell.querySelector('button[aria-label="Toggle flyout"]') : null;
    if (toggle) toggle.addEventListener("click", () => renderGh(""));
  }
}

/** 5. Interactive Workday search-and-pick prompts (single-select & multi-select chips). */
function activateWorkdayPrompts(): void {
  const boxes = Array.from(document.querySelectorAll<HTMLElement>('[data-automation-id="multiSelectContainer"][data-wd]'));
  if (boxes.length === 0) return;

  const chipEl = (label: string) =>
    makeEl(
      `<li data-automation-id="menuItem" role="presentation"><div role="option" data-automation-id="selectedItem" aria-label="${esc(label)}, press delete to clear"><div data-automation-id="DELETE_charm" role="presentation"></div><p data-automation-id="promptOption" data-automation-label="${esc(label)}">${esc(label)}</p></div></li>`,
    );

  const chipsOf = (b: HTMLElement): string[] =>
    Array.from(b.querySelectorAll<HTMLElement>('[data-automation-id="selectedItem"] [data-automation-id="promptOption"]'))
      .map(p => p.dataset.automationLabel ?? "");

  const popupOf = (b: HTMLElement): HTMLElement | undefined =>
    Array.from(document.querySelectorAll<HTMLElement>('[data-automation-id="responsiveMonikerPrompt"]'))
      .find(p => p.dataset.associatedWidget === b.id);

  const closePopup = (b: HTMLElement) => {
    const p = popupOf(b);
    if (p) (p.parentElement?.hasAttribute("data-behavior-click-outside-close") ? p.parentElement : p).remove();
  };

  const render = (b: HTMLElement, q: string) => {
    closePopup(b);
    const key = b.dataset.wd ?? "";
    const cat = WORKDAY_PROMPT_CATALOGS[key];
    if (!cat) return;
    const held = chipsOf(b);
    const multi = cat.mode === "multiselect";
    const top = makeEl(`<div data-behavior-click-outside-close="topmost" style="position:absolute;left:400px;top:${b.getBoundingClientRect().bottom + scrollY}px"></div>`);
    const prompt = makeEl(
      `<div data-automation-id="responsiveMonikerPrompt" data-associated-widget="${esc(b.id)}" data-uxi-widget-type="prompt" data-uxi-prompt-type="${cat.mode}" data-automation-type="${multi ? "multiSelectPrompt" : "singleSelectPrompt"}"></div>`,
    );
    const list = makeEl('<div data-uxi-widget-type="multiselectlist" data-uxi-multiselectlist-issearch="true"><div data-automation-id="activeListContainer" role="listbox"></div></div>');
    prompt.append(list);
    top.append(prompt);
    const lb = list.firstElementChild as HTMLElement;
    const ql = q.trim().toLowerCase();
    for (const c of cat.items) {
      if (ql && !c.l.toLowerCase().includes(ql)) continue;
      const on = held.includes(c.l);
      const item = makeEl(`<div role="option" data-automation-id="menuItem" aria-selected="${on}" aria-label="${esc(c.l)}${on ? " checked" : " not checked"}"></div>`);
      if (c.t === "category") {
        item.append(makeEl(`<div data-automation-id="promptNode" data-uxi-multiselectlistitem-hassidecharm="true"><div data-automation-id="promptOption" data-automation-label="${esc(c.l)}">${esc(c.l)}</div></div>`));
      } else {
        const ctl = multi
          ? `<input type="checkbox" data-automation-id="checkboxPanel" aria-checked="${on}">`
          : `<input type="radio" data-automation-id="radioBtn" aria-checked="${on}">`;
        item.append(
          makeEl(
            `<div data-automation-id="promptLeafNode" data-automation-checked="${on ? "Checked" : "Not Checked"}" data-uxi-multiselectlistitem-isselected="${on}" data-uxi-multiselectlistitem-hassidecharm="false">${ctl}<div data-automation-id="promptOption" data-automation-label="${esc(c.l)}">${esc(c.l)}</div></div>`,
          ),
        );
      }
      lb.append(item);
    }
    document.body.append(top);
  };

  document.addEventListener("keydown", (e: KeyboardEvent) => {
    const i = e.target as HTMLInputElement | null;
    if (e.key !== "Enter" || !i?.matches?.('input[data-uxi-widget-type="selectinput"]')) return;
    const b = i.closest<HTMLElement>('[data-uxi-widget-type="multiselect"]');
    if (!b || !b.dataset.wd) return;
    setTimeout(() => render(b, i.value), 40);
  });

  document.addEventListener("focusout", (e: FocusEvent) => {
    const i = e.target as HTMLInputElement | null;
    if (i?.matches?.('input[data-uxi-widget-type="selectinput"]')) i.value = "";
  });

  document.addEventListener("mousedown", (e: MouseEvent) => {
    const t = e.target as HTMLElement | null;
    const leaf = t?.closest?.<HTMLElement & { __down?: boolean }>('[data-automation-id="promptLeafNode"]');
    if (leaf) leaf.__down = true;
  });

  document.addEventListener("click", (e: MouseEvent) => {
    const t = e.target as HTMLElement | null;
    const leaf = t?.closest?.<HTMLElement & { __down?: boolean }>('[data-automation-id="promptLeafNode"]');
    const prompt = t?.closest?.<HTMLElement>('[data-automation-id="responsiveMonikerPrompt"]');
    const charm = t?.closest?.<HTMLElement>('[data-automation-id="DELETE_charm"]');
    if (charm) {
      const chip = charm.closest("li");
      if (chip) setTimeout(() => chip.remove(), 30);
    }
    if (leaf && leaf.__down && prompt) {
      leaf.__down = false;
      const b = document.getElementById(prompt.dataset.associatedWidget ?? "") as HTMLElement | null;
      const label = leaf.querySelector<HTMLElement>("[data-automation-label]")?.dataset.automationLabel ?? "";
      if (b && label) {
        const ul = b.querySelector("ul");
        const cat = WORKDAY_PROMPT_CATALOGS[b.dataset.wd ?? ""];
        if (ul && cat) {
          const have = chipsOf(b).includes(label);
          if (cat.mode === "singleselect") {
            ul.replaceChildren(chipEl(label));
            closePopup(b);
          } else if (have) {
            Array.from(ul.children).find(li => li.textContent === label)?.remove();
          } else {
            ul.append(chipEl(label));
          }
        }
      }
    }
    for (const p of Array.from(document.querySelectorAll<HTMLElement>('[data-automation-id="responsiveMonikerPrompt"]'))) {
      const b = document.getElementById(p.dataset.associatedWidget ?? "");
      if (t && !p.contains(t) && !(b && b.contains(t))) {
        (p.parentElement?.hasAttribute("data-behavior-click-outside-close") ? p.parentElement : p).remove();
      }
    }
  });
}

/** 6. Interactive Workday listbox buttons (button[aria-haspopup="listbox"]). */
function activateWorkdayListboxes(): void {
  const buttons = Array.from(document.querySelectorAll<HTMLButtonElement>('button[aria-haspopup="listbox"]'));
  for (const btn of buttons) {
    const options = WORKDAY_LISTBOX_CATALOGS[btn.id];
    if (!options) continue;
    const listId = `${btn.id}-listbox`;
    const close = () => {
      document.getElementById(listId)?.remove();
      btn.setAttribute("aria-expanded", "false");
    };
    const open = () => {
      close();
      const lb = document.createElement("ul");
      lb.id = listId;
      lb.setAttribute("role", "listbox");
      lb.style.position = "absolute";
      lb.style.background = "#fff";
      lb.style.border = "1px solid #888";
      lb.style.listStyle = "none";
      lb.style.padding = "4px";
      for (const optText of options) {
        const li = document.createElement("li");
        li.setAttribute("role", "option");
        li.textContent = optText;
        li.setAttribute("aria-selected", btn.textContent?.trim() === optText ? "true" : "false");
        const pick = (e: Event) => {
          e.preventDefault();
          btn.textContent = optText;
          close();
          btn.dispatchEvent(new Event("change", { bubbles: true }));
        };
        li.addEventListener("mousedown", pick);
        li.addEventListener("click", pick);
        lb.appendChild(li);
      }
      document.body.appendChild(lb);
      btn.setAttribute("aria-controls", listId);
      btn.setAttribute("aria-expanded", "true");
    };
    btn.addEventListener("click", () => {
      if (document.getElementById(listId)) close();
      else open();
    });
  }
}

/** 7. Interactive Workday repeatable sections (Work Experience Add/Delete + split-date spinbuttons + checkbox). */
function activateWorkdayRepeaters(): void {
  const sections = Array.from(document.querySelectorAll<HTMLElement>('[role="group"][aria-labelledby$="-section"]'));
  let instanceCounter = 10;

  for (const group of sections) {
    const addBtn = group.querySelector<HTMLButtonElement>('button[data-automation-id="add-button"]');
    if (!addBtn) continue;
    const slug = (group.getAttribute("aria-labelledby") ?? "").replace(/-section$/, "");
    let entryCount = group.querySelectorAll('[role="group"][aria-labelledby$="-panel"]').length;

    const buildEntry = (): HTMLElement => {
      entryCount++;
      const panelId = `${slug}-${entryCount}-panel`;
      const p = `workExperience-${(instanceCounter += 3)}`;
      const heading = slug.replace(/-/g, " ");
      const entry = makeEl(
        `<div role="group" aria-labelledby="${esc(panelId)}"><div><h5 id="${esc(panelId)}">${esc(heading)} ${entryCount}</h5><button type="button">Delete</button></div><div class="wd-entry-body"></div></div>`,
      );
      entry.querySelector("button")!.addEventListener("click", () => {
        setTimeout(() => entry.remove(), 30);
      });
      const body = entry.querySelector(".wd-entry-body") as HTMLElement;
      body.append(
        makeEl(`<div data-automation-id="formField-jobTitle"><label for="${p}--jobTitle">Job Title*</label><input id="${p}--jobTitle" type="text" name="jobTitle"></div>`),
        makeEl(`<div data-automation-id="formField-companyName"><label for="${p}--companyName">Company*</label><input id="${p}--companyName" type="text" name="companyName"></div>`),
      );
      const boxWrap = makeEl(
        `<div data-automation-id="formField-currentlyWorkHere"><input type="checkbox" id="${p}--currentlyWorkHere" name="currentlyWorkHere"><label for="${p}--currentlyWorkHere">I currently work here</label></div>`,
      );
      const fromWrap = makeEl(
        `<div data-automation-id="formField-startDate"><fieldset><legend>From*</legend><div><div data-automation-id="dateInputWrapper" role="group"><input type="text" role="spinbutton" data-automation-id="dateSectionMonth-input" aria-label="Month" id="${p}--startDate-dateSectionMonth-input"><input type="text" role="spinbutton" data-automation-id="dateSectionYear-input" aria-label="Year" id="${p}--startDate-dateSectionYear-input"></div></div></fieldset></div>`,
      );
      const toWrap = makeEl(
        `<div data-automation-id="formField-endDate"><fieldset><legend>To*</legend><div><div data-automation-id="dateInputWrapper" role="group"><input type="text" role="spinbutton" data-automation-id="dateSectionMonth-input" aria-label="Month" id="${p}--endDate-dateSectionMonth-input"><input type="text" role="spinbutton" data-automation-id="dateSectionYear-input" aria-label="Year" id="${p}--endDate-dateSectionYear-input"></div></div></fieldset></div>`,
      );
      const cb = boxWrap.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
      cb.addEventListener("change", () => {
        if (cb.checked) toWrap.remove();
        else fromWrap.after(toWrap);
      });
      body.append(boxWrap, fromWrap, toWrap);
      return entry;
    };

    addBtn.addEventListener("click", () => {
      setTimeout(() => {
        group.insertBefore(buildEntry(), addBtn);
        addBtn.textContent = "Add Another";
      }, 50);
    });
  }
}

/** 8. Interactive Workday hidden file upload confirmation widget. */
function activateWorkdayUploads(): void {
  const inputs = Array.from(document.querySelectorAll<HTMLInputElement>('input[type="file"][data-automation-id="file-upload-input-ref"]'));
  for (const input of inputs) {
    const group = input.closest('[role="group"]') ?? input.closest('[data-automation-id="attachments-FileUpload"]');
    if (!group) continue;
    let items = group.querySelector<HTMLElement>('[data-automation-id="file-upload-items"]');
    if (!items) {
      items = document.createElement("div");
      items.setAttribute("data-automation-id", "file-upload-items");
      group.appendChild(items);
    }
    input.addEventListener("change", () => {
      const f = input.files?.[0];
      if (!f) return;
      const name = f.name;
      setTimeout(() => {
        const item = document.createElement("div");
        item.setAttribute("data-automation-id", "file-upload-item");
        const span = document.createElement("span");
        span.textContent = name;
        const del = document.createElement("button");
        del.type = "button";
        del.setAttribute("data-automation-id", "delete-file");
        del.setAttribute("aria-label", "Delete");
        del.textContent = "Delete";
        del.addEventListener("click", () => item.remove());
        item.append(span, " ", del);
        items!.appendChild(item);
        input.value = "";
      }, 50);
    });
  }
}

activateAriaRadiogroups();
activateAriaCheckboxes();
activateAshbyComboboxes();
activateGreenhouseComboboxes();
activateWorkdayPrompts();
activateWorkdayListboxes();
activateWorkdayRepeaters();
activateWorkdayUploads();
