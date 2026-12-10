// Shared accessible form-control builders for the extension popup.
// Enforces explicit <label for="..."> (WCAG H44), optional aria-describedby (WCAG ARIA1),
// and compile-time + runtime non-empty IDs and labels.

type Trim<S extends string> =
  S extends ` ${infer R}` | `\t${infer R}` | `\n${infer R}` | `\r${infer R}` ? Trim<R>
  : S extends `${infer L} ` | `${infer L}\t` | `${infer L}\n` | `${infer L}\r` ? Trim<L>
  : S;

/** Rejects empty or whitespace-only string literals at compile time while allowing runtime `string`. */
export type NonEmptyString<S extends string> = Trim<S> extends "" ? never : S;

export interface SelectOption {
  value: string;
  text?: string;
}

export interface LabeledControlBase<Id extends string = string, Label extends string = string> {
  id: NonEmptyString<Id>;
  label: NonEmptyString<Label>;
  description?: string;
  descriptionId?: string;
  descriptionClassName?: string;
  labelClassName?: string;
  controlClassName?: string;
  fieldClassName?: string;
}

export interface LabeledInputOptions<Id extends string = string, Label extends string = string>
  extends LabeledControlBase<Id, Label> {
  type?: string;
  placeholder?: string;
  autocomplete?: string;
  readonly?: boolean;
  checked?: boolean;
  value?: string;
  onInput?: (ev: Event) => void;
  onChange?: (ev: Event) => void;
  onKeyDown?: (ev: KeyboardEvent) => void;
}

export interface LabeledSelectOptions<Id extends string = string, Label extends string = string>
  extends LabeledControlBase<Id, Label> {
  options?: readonly SelectOption[];
  onChange?: (ev: Event) => void;
  onKeyDown?: (ev: KeyboardEvent) => void;
}

export interface LabeledTextareaOptions<Id extends string = string, Label extends string = string>
  extends LabeledControlBase<Id, Label> {
  placeholder?: string;
  value?: string;
  rows?: number;
  onInput?: (ev: Event) => void;
  onChange?: (ev: Event) => void;
  onKeyDown?: (ev: KeyboardEvent) => void;
}

export interface LabeledFieldResult<T extends HTMLElement> {
  field: HTMLDivElement;
  label: HTMLLabelElement;
  control: T;
  description: HTMLDivElement | null;
}

export interface SettingCheckboxOptions<Id extends string = string, Label extends string = string> {
  kind: "checkbox";
  id: NonEmptyString<Id>;
  label: NonEmptyString<Label>;
  description?: string;
  descriptionId?: string;
  checked?: boolean;
  controlClassName?: string;
  onChange?: (ev: Event) => void;
}

export interface SettingSelectOptions<Id extends string = string, Label extends string = string> {
  kind: "select";
  id: NonEmptyString<Id>;
  label: NonEmptyString<Label>;
  description?: string;
  descriptionId?: string;
  options?: readonly SelectOption[];
  controlClassName?: string;
  onChange?: (ev: Event) => void;
}

export type SettingRowOptions<Id extends string = string, Label extends string = string> =
  | SettingCheckboxOptions<Id, Label>
  | SettingSelectOptions<Id, Label>;

export interface SettingRowResult<T extends HTMLInputElement | HTMLSelectElement = HTMLInputElement | HTMLSelectElement> {
  row: HTMLDivElement;
  info: HTMLDivElement;
  label: HTMLLabelElement;
  description: HTMLDivElement | null;
  control: T;
}

function requireNonEmpty(kind: "id" | "label", value: string): string {
  if (typeof value !== "string" || value.trim().length === 0) {
    throw new Error(`formcontrols: ${kind} must be a non-empty string`);
  }
  return value;
}

function createOption(opt: SelectOption): HTMLOptionElement {
  const o = document.createElement("option");
  o.value = opt.value;
  o.textContent = opt.text ?? opt.value;
  return o;
}

function createLabel(id: string, text: string, className?: string): HTMLLabelElement {
  const label = document.createElement("label");
  label.htmlFor = id;
  label.setAttribute("for", id);
  label.textContent = text;
  if (className) label.className = className;
  return label;
}

function createDescription(
  id: string,
  description: string | undefined,
  descriptionId: string | undefined,
  className: string,
): HTMLDivElement | null {
  if (!description || description.trim().length === 0) return null;
  const desc = document.createElement("div");
  desc.id = descriptionId && descriptionId.trim().length > 0 ? descriptionId : `${id}-desc`;
  desc.className = className;
  desc.textContent = description;
  return desc;
}

function assembleField<T extends HTMLElement>(
  label: HTMLLabelElement,
  control: T,
  description: HTMLDivElement | null,
  fieldClassName?: string,
): LabeledFieldResult<T> {
  const field = document.createElement("div");
  if (fieldClassName) field.className = fieldClassName;
  if (description) {
    control.setAttribute("aria-describedby", description.id);
    field.append(label, control, description);
  } else {
    field.append(label, control);
  }
  return { field, label, control, description };
}

/** Build an explicitly labeled `<input>` with optional `aria-describedby` helper text. */
export function buildLabeledInput<Id extends string, Label extends string>(
  opts: LabeledInputOptions<Id, Label>,
): LabeledFieldResult<HTMLInputElement> {
  const id = requireNonEmpty("id", opts.id);
  const text = requireNonEmpty("label", opts.label);
  const label = createLabel(id, text, opts.labelClassName);
  const input = document.createElement("input");
  input.id = id;
  input.type = opts.type ?? "text";
  if (opts.controlClassName) input.className = opts.controlClassName;
  if (opts.placeholder !== undefined) input.placeholder = opts.placeholder;
  if (opts.autocomplete !== undefined) input.setAttribute("autocomplete", opts.autocomplete);
  if (opts.readonly) {
    input.readOnly = true;
    input.setAttribute("readonly", "");
  }
  if (opts.checked !== undefined) input.checked = opts.checked;
  if (opts.value !== undefined) input.value = opts.value;
  if (opts.onInput) input.oninput = opts.onInput;
  if (opts.onChange) input.onchange = opts.onChange;
  if (opts.onKeyDown) input.onkeydown = opts.onKeyDown;
  const desc = createDescription(id, opts.description, opts.descriptionId, opts.descriptionClassName ?? "field-desc");
  return assembleField(label, input, desc, opts.fieldClassName);
}

/** Build an explicitly labeled `<select>` with optional `aria-describedby` helper text. */
export function buildLabeledSelect<Id extends string, Label extends string>(
  opts: LabeledSelectOptions<Id, Label>,
): LabeledFieldResult<HTMLSelectElement> {
  const id = requireNonEmpty("id", opts.id);
  const text = requireNonEmpty("label", opts.label);
  const label = createLabel(id, text, opts.labelClassName);
  const select = document.createElement("select");
  select.id = id;
  if (opts.controlClassName) select.className = opts.controlClassName;
  if (opts.options) select.append(...opts.options.map(createOption));
  if (opts.onChange) select.onchange = opts.onChange;
  if (opts.onKeyDown) select.onkeydown = opts.onKeyDown;
  const desc = createDescription(id, opts.description, opts.descriptionId, opts.descriptionClassName ?? "field-desc");
  return assembleField(label, select, desc, opts.fieldClassName);
}

/** Build an explicitly labeled `<textarea>` with optional `aria-describedby` helper text. */
export function buildLabeledTextarea<Id extends string, Label extends string>(
  opts: LabeledTextareaOptions<Id, Label>,
): LabeledFieldResult<HTMLTextAreaElement> {
  const id = requireNonEmpty("id", opts.id);
  const text = requireNonEmpty("label", opts.label);
  const label = createLabel(id, text, opts.labelClassName);
  const textarea = document.createElement("textarea");
  textarea.id = id;
  if (opts.controlClassName) textarea.className = opts.controlClassName;
  if (opts.placeholder !== undefined) textarea.placeholder = opts.placeholder;
  if (opts.value !== undefined) textarea.value = opts.value;
  if (opts.rows !== undefined) textarea.rows = opts.rows;
  if (opts.onInput) textarea.oninput = opts.onInput;
  if (opts.onChange) textarea.onchange = opts.onChange;
  if (opts.onKeyDown) textarea.onkeydown = opts.onKeyDown;
  const desc = createDescription(id, opts.description, opts.descriptionId, opts.descriptionClassName ?? "field-desc");
  return assembleField(label, textarea, desc, opts.fieldClassName);
}

/** Build a Settings tab row linking `.setting-title` `<label for>` and optional `.setting-desc` via `aria-describedby`. */
export function buildSettingRow<Id extends string, Label extends string>(
  opts: SettingCheckboxOptions<Id, Label>,
): SettingRowResult<HTMLInputElement>;
export function buildSettingRow<Id extends string, Label extends string>(
  opts: SettingSelectOptions<Id, Label>,
): SettingRowResult<HTMLSelectElement>;
export function buildSettingRow<Id extends string, Label extends string>(
  opts: SettingRowOptions<Id, Label>,
): SettingRowResult<HTMLInputElement | HTMLSelectElement> {
  const id = requireNonEmpty("id", opts.id);
  const text = requireNonEmpty("label", opts.label);
  const row = document.createElement("div");
  row.className = "setting-row";

  const info = document.createElement("div");
  info.className = "setting-info";

  const label = createLabel(id, text, "setting-title");
  const description = createDescription(id, opts.description, opts.descriptionId, "setting-desc");
  info.append(label);
  if (description) info.append(description);

  let control: HTMLInputElement | HTMLSelectElement;
  if (opts.kind === "select") {
    const select = document.createElement("select");
    select.id = id;
    if (opts.controlClassName) select.className = opts.controlClassName;
    if (opts.options) select.append(...opts.options.map(createOption));
    if (opts.onChange) select.onchange = opts.onChange;
    control = select;
  } else {
    const input = document.createElement("input");
    input.type = "checkbox";
    input.id = id;
    if (opts.controlClassName) input.className = opts.controlClassName;
    if (opts.checked !== undefined) input.checked = opts.checked;
    if (opts.onChange) input.onchange = opts.onChange;
    control = input;
  }

  if (description) {
    control.setAttribute("aria-describedby", description.id);
  }

  row.append(info, control);
  return { row, info, label, description, control };
}
