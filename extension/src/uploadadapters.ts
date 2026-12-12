// Per-portal ATS upload adapter registry.
// Provides deterministic container resolution, async upload progress/spinner detection,
// confirmed file-item detection, portal-specific error banner detection, duplicate-send
// protection, user file-deletion detection, and attachment metadata verification across
// Workday, Greenhouse, Lever, Ashby, iCIMS, SuccessFactors, and generic career sites.
import { detectPortal, type PortalId, type QueryableDoc } from "./portal";
import {
  UPLOAD_ITEM,
  onUploadsReset,
  resetUploadsSent,
  uploadChanged,
  uploadRoot,
  uploadSnapshot,
  uploadWidget,
} from "./wdupload";

export type UploadPortalId =
  | "workday"
  | "greenhouse"
  | "lever"
  | "ashby"
  | "icims"
  | "successfactors"
  | "generic";

export interface ExpectedFile {
  name: string;
  size: number;
}

export interface UploadSnapshot {
  /** Pre-upload elements inside the container for diff-based confirmation. */
  elements: ReadonlySet<Element>;
  /** Number of active confirmed upload items before the file was sent. */
  itemCount: number;
  /** Number of active error banners before the file was sent. */
  errorCount: number;
  /** Resolved upload container at snapshot time. */
  container: Element | null;
}

export type UploadCheckStatus = "confirmed" | "pending" | "error" | "idle";

export interface UploadState {
  status: UploadCheckStatus;
  /** Confirmed uploaded file items currently visible in the container. */
  items: number;
  /** Portal error message text when status === "error". */
  error?: string;
}

export interface UploadAdapter {
  readonly id: UploadPortalId;
  /** True when the portal always uploads asynchronously on change (e.g. Workday). */
  readonly alwaysAsync: boolean;
  /** Whether this adapter matches the given file input / document / URL. */
  matches(el: Element, doc?: Document | null, href?: string): boolean;
  /** Resolve the upload container enclosing the input, progress indicator, items, and errors. */
  resolveContainer(el: Element): Element | null;
  /** Capture pre-upload DOM state inside the container. */
  snapshot(el: Element): UploadSnapshot;
  /** Detect whether an upload is currently in progress (spinner, progress bar, busy indicator). */
  isPending(el: Element, container?: Element | null): boolean;
  /** Count confirmed uploaded file items currently rendered inside the container. */
  itemCount(el: Element, container?: Element | null): number;
  /** Detect an explicit upload error message/banner inside the container (null when none). */
  detectError(el: Element, container?: Element | null, before?: UploadSnapshot): string | null;
  /** Whether the container now confirms a newly uploaded file relative to `before`. */
  hasConfirmed(el: Element, before: UploadSnapshot, expected?: ExpectedFile): boolean;
  /** Evaluate the current upload state (error > pending > confirmed > idle). */
  inspect(el: Element, before?: UploadSnapshot, expected?: ExpectedFile): UploadState;
  /**
   * Verify whether the input/container currently holds an attached file.
   * When `expected` is provided, verifies both file name and byte size from `el.files[0]`,
   * or (when the widget cleared/remounted the input) from a confirmed DOM item paired with
   * matching recorded metadata.
   */
  verifyAttachment(el: Element, expected?: ExpectedFile): boolean;
  /** Whether the widget currently holds a file or has an active async duplicate-send guard. */
  holdsAttachment(el: Element): boolean;
  /** Record that Vani sent `expected` to this widget on the current page. */
  noteSent(el: Element, expected?: ExpectedFile, asyncUpload?: boolean): void;
  /** Record that a send was visibly confirmed in the DOM (and optional confirmed node(s)). */
  noteConfirmed(el: Element, expected?: ExpectedFile, confirmedNodes?: Iterable<Element>): void;
  /** Forget a sent record (e.g. after rejection or error). */
  forgetSent(el: Element): void;
  /** Whether Vani sent a file to this widget on this page and it has not been deleted. */
  wasSent(el: Element): boolean;
  /** Whether a previously confirmed file on this widget was subsequently deleted by the user. */
  wasDeleted(el: Element): boolean;
  /** Return the expected file metadata recorded for this widget on the current page, if any. */
  sentFile(el: Element): ExpectedFile | null;
  /** Reset all cached state for this adapter (called on SPA route changes). */
  reset(): void;
}

interface SentRecord {
  page: string;
  saw: boolean;
  async: boolean;
  file?: ExpectedFile;
  confirmedNodes?: Set<Element>;
}

const MAX_SENT_RECORDS = 128;
const DELETE_WORDS = /\b(delete|remove|clear)\b/i;

function isFileInput(el: Element | null | undefined): el is HTMLInputElement {
  if (!el || typeof el !== "object") return false;
  const tag = (el.localName ?? el.tagName ?? "").toLowerCase();
  return tag === "input" && (el as HTMLInputElement).type === "file";
}

function safeClosest(el: Element | null | undefined, selector: string): Element | null {
  if (!el || typeof el.closest !== "function") return null;
  try {
    return el.closest(selector);
  } catch {
    return null;
  }
}

function safeQueryAll(root: Element | null | undefined, selector: string): Element[] {
  if (!root || typeof root.querySelectorAll !== "function") return [];
  try {
    return Array.from(root.querySelectorAll(selector));
  } catch {
    return [];
  }
}

function safeMatches(el: Element | null | undefined, selector: string): boolean {
  if (!el || typeof el.matches !== "function") return false;
  try {
    return el.matches(selector);
  } catch {
    return false;
  }
}

function fileInputCount(container: Element): number {
  return safeQueryAll(container, "input[type='file']").length;
}

/** True when an element is not explicitly hidden via `hidden`, `aria-hidden="true"`, or CSS display/visibility. */
function isActiveElement(n: Element): boolean {
  if (typeof n.hasAttribute === "function" && n.hasAttribute("hidden")) return false;
  if (typeof n.getAttribute === "function" && n.getAttribute("aria-hidden") === "true") return false;
  const st = (n as HTMLElement).style;
  if (st && (st.display === "none" || st.visibility === "hidden" || st.visibility === "collapse")) return false;
  const cs = n.ownerDocument?.defaultView?.getComputedStyle?.(n);
  if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse")) return false;
  return true;
}

function elementText(n: Element): string {
  return `${n.textContent ?? ""} ${typeof n.getAttribute === "function" ? (n.getAttribute("aria-label") ?? "") : ""}`
    .replace(/\s+/g, " ")
    .trim();
}

export function parseVaniFileMark(mark: string | null): ExpectedFile | null {
  if (!mark) return null;
  const idx = mark.lastIndexOf("\t");
  if (idx <= 0) return null;
  const name = mark.slice(0, idx);
  const size = Number(mark.slice(idx + 1));
  if (!name || !Number.isFinite(size) || size < 0) return null;
  return { name, size };
}

function pageKeyOf(el: Element): string {
  const loc = el.ownerDocument?.location;
  if (!loc) return "";
  return `${loc.origin ?? ""}${loc.pathname ?? ""}`;
}

function portalIdOf(el: Element, doc?: Document | null, href?: string): PortalId {
  const d = doc !== undefined ? doc : (el.ownerDocument ?? null);
  const h = href ?? d?.location?.href;
  if (!d && !h) return "general";
  try {
    return detectPortal(d as QueryableDoc | null, h).id;
  } catch {
    return "general";
  }
}

interface AdapterConfig {
  id: UploadPortalId;
  alwaysAsync?: boolean;
  portalId?: PortalId;
  /** Additional DOM selector checked via `el.closest(...)` when URL/portal detection is unavailable. */
  domMatchSelector?: string;
  /** Preferred container selectors in priority order. */
  containerSelector?: string;
  /** Selector for active progress/spinner elements. */
  pendingSelector: string;
  /** Selector for confirmed uploaded file row/item elements. */
  itemSelector: string;
  /** Selector for error banner/message elements. */
  errorSelector: string;
  /** Optional custom container resolver (e.g. Workday uploadRoot). */
  customContainer?: (el: Element) => Element | null;
  /** Optional custom snapshot collector. */
  customSnapshot?: (container: Element) => Set<Element>;
  /** Optional custom structural confirmation check (e.g. Workday uploadChanged). */
  customConfirmed?: (container: Element, before: UploadSnapshot, el: Element) => boolean;
}

class BaseUploadAdapter implements UploadAdapter {
  readonly id: UploadPortalId;
  readonly alwaysAsync: boolean;
  private readonly cfg: AdapterConfig;
  private readonly sent = new Map<string, SentRecord>();
  private readonly deleted = new Set<string>();
  private containerIds = new WeakMap<Element, number>();
  private nextContainerId = 1;

  constructor(cfg: AdapterConfig) {
    this.cfg = cfg;
    this.id = cfg.id;
    this.alwaysAsync = cfg.alwaysAsync === true;
  }

  matches(el: Element, doc?: Document | null, href?: string): boolean {
    if (this.cfg.id === "generic") return true;
    if (this.cfg.customContainer && this.cfg.customContainer(el) !== null) return true;
    if (this.cfg.portalId && portalIdOf(el, doc, href) === this.cfg.portalId) return true;
    if (this.cfg.domMatchSelector && safeClosest(el, this.cfg.domMatchSelector) !== null) return true;
    return false;
  }

  resolveContainer(el: Element): Element | null {
    if (!isFileInput(el)) return null;
    if (this.cfg.customContainer) {
      const custom = this.cfg.customContainer(el);
      if (custom) return custom;
    }
    if (this.cfg.containerSelector) {
      const candidate = safeClosest(el, this.cfg.containerSelector);
      if (candidate && fileInputCount(candidate) <= 1) return candidate;
    }
    const widget = uploadWidget(el);
    if (widget) return widget;
    // Fallback for unit-test / minimal DOM containers without layout rects
    const generic = safeClosest(
      el,
      ".file-upload, [data-automation-id*='file'], [class*='upload'], [class*='dropzone'], fieldset, [role='group']",
    );
    if (generic && fileInputCount(generic) <= 1) return generic;
    return null;
  }

  private stableContainerId(container: Element): string {
    const attr =
      (typeof container.getAttribute === "function"
        ? (container.getAttribute("aria-labelledby") ??
          container.getAttribute("data-automation-id") ??
          container.getAttribute("data-field") ??
          container.getAttribute("data-testid") ??
          container.getAttribute("data-qa") ??
          container.getAttribute("id"))
        : null) ?? "";
    if (attr) return `c:${attr}`;
    let id = this.containerIds.get(container);
    if (!id) {
      id = this.nextContainerId++;
      this.containerIds.set(container, id);
    }
    return `ref:${id}`;
  }

  private recordKey(el: Element): { page: string; key: string } | null {
    if (!isFileInput(el)) return null;
    const page = pageKeyOf(el);
    const container = this.resolveContainer(el);
    if (container) {
      return { page, key: `${page}|${this.stableContainerId(container)}` };
    }
    const inpId =
      el.name ||
      el.id ||
      (typeof el.getAttribute === "function"
        ? (el.getAttribute("data-automation-id") ?? el.getAttribute("data-qa") ?? el.getAttribute("data-testid") ?? "")
        : "");
    if (inpId) return { page, key: `${page}|i:${inpId}` };
    let cid = this.containerIds.get(el);
    if (!cid) {
      cid = this.nextContainerId++;
      this.containerIds.set(el, cid);
    }
    return { page, key: `${page}|el:${cid}` };
  }

  private pruneOtherPages(page: string): void {
    for (const [key, rec] of this.sent) {
      if (rec.page !== page) this.sent.delete(key);
    }
    if (this.sent.size > MAX_SENT_RECORDS) {
      const oldest = this.sent.keys().next().value;
      if (oldest !== undefined) this.sent.delete(oldest);
    }
  }

  private activeErrors(container: Element): Element[] {
    return safeQueryAll(container, this.cfg.errorSelector).filter(n => isActiveElement(n) && elementText(n).length > 0);
  }

  private activeItems(container: Element): Element[] {
    const errors = new Set(this.activeErrors(container));
    const pending = new Set(this.activePending(container));
    return safeQueryAll(container, this.cfg.itemSelector).filter(n => {
      if (!isActiveElement(n)) return false;
      if (errors.has(n) || pending.has(n)) return false;
      if (safeMatches(n, this.cfg.errorSelector) && elementText(n).length > 0) return false;
      // Ignore empty pre-rendered placeholder containers (e.g. empty .file-upload__filename or file-upload-items list).
      if (elementText(n).length === 0 && (n.children?.length ?? 0) === 0) return false;
      return true;
    });
  }

  private activePending(container: Element): Element[] {
    const list: Element[] = [];
    if (safeMatches(container, this.cfg.pendingSelector) && isActiveElement(container)) list.push(container);
    for (const n of safeQueryAll(container, this.cfg.pendingSelector)) {
      if (isActiveElement(n)) list.push(n);
    }
    return list;
  }

  snapshot(el: Element): UploadSnapshot {
    const container = this.resolveContainer(el);
    if (!container) {
      return { elements: new Set(), itemCount: 0, errorCount: 0, container: null };
    }
    const elements = this.cfg.customSnapshot
      ? this.cfg.customSnapshot(container)
      : new Set(safeQueryAll(container, `${this.cfg.itemSelector}, button, [role='button'], [data-automation-id], [data-testid]`));
    return {
      elements,
      itemCount: this.activeItems(container).length,
      errorCount: this.activeErrors(container).length,
      container,
    };
  }

  isPending(el: Element, container?: Element | null): boolean {
    const root = container !== undefined ? container : this.resolveContainer(el);
    if (!root) return false;
    return this.activePending(root).length > 0;
  }

  itemCount(el: Element, container?: Element | null): number {
    const root = container !== undefined ? container : this.resolveContainer(el);
    if (!root) return 0;
    return this.activeItems(root).length;
  }

  detectError(el: Element, container?: Element | null, before?: UploadSnapshot): string | null {
    const root = container !== undefined ? container : this.resolveContainer(el);
    if (!root) return null;
    const errors = this.activeErrors(root);
    if (errors.length === 0) return null;
    if (before && errors.length <= before.errorCount && errors.every(e => before.elements.has(e))) {
      return null;
    }
    const first = errors[errors.length - 1]!;
    return elementText(first) || "Upload failed";
  }

  private findNewConfirmedNodes(container: Element, before: UploadSnapshot, el: Element): Element[] {
    const items = this.activeItems(container);
    const freshItems = items.filter(n => !before.elements.has(n));
    if (freshItems.length > 0) return freshItems;
    if (items.length > before.itemCount) return items;

    // Detect a newly added delete/remove button inside the container (not an error/spinner).
    const errors = new Set(this.activeErrors(container));
    const pending = new Set(this.activePending(container));
    const freshButtons: Element[] = [];
    for (const btn of safeQueryAll(container, "button, [role='button']")) {
      if (before.elements.has(btn) || btn === el || btn.contains?.(el)) continue;
      if (!isActiveElement(btn) || errors.has(btn) || pending.has(btn)) continue;
      const bag = `${btn.getAttribute?.("aria-label") ?? ""} ${btn.getAttribute?.("data-automation-id") ?? ""} ${btn.getAttribute?.("class") ?? ""} ${btn.textContent ?? ""}`;
      if (DELETE_WORDS.test(bag)) freshButtons.push(btn);
    }
    return freshButtons;
  }

  hasConfirmed(el: Element, before: UploadSnapshot, _expected?: ExpectedFile): boolean {
    const root = before.container && before.container.isConnected !== false ? before.container : this.resolveContainer(el);
    if (!root) return false;
    if (this.detectError(el, root, before) !== null) return false;
    const fresh = this.findNewConfirmedNodes(root, before, el);
    if (fresh.length > 0) {
      this.noteConfirmed(el, _expected, fresh);
      return true;
    }
    if (this.cfg.customConfirmed && this.cfg.customConfirmed(root, before, el)) {
      this.noteConfirmed(el, _expected);
      return true;
    }
    return false;
  }

  inspect(el: Element, before?: UploadSnapshot, expected?: ExpectedFile): UploadState {
    const root = before?.container && before.container.isConnected !== false ? before.container : this.resolveContainer(el);
    const items = this.itemCount(el, root);
    const error = this.detectError(el, root, before);
    if (error !== null) return { status: "error", items, error };
    if (this.isPending(el, root)) return { status: "pending", items };
    if (before ? this.hasConfirmed(el, before, expected) : items > 0) {
      return { status: "confirmed", items: Math.max(items, this.itemCount(el, root)) };
    }
    return { status: "idle", items };
  }

  private hasLiveConfirmedNodes(rec: SentRecord, container: Element | null): boolean {
    if (!rec.confirmedNodes || rec.confirmedNodes.size === 0) return false;
    for (const node of rec.confirmedNodes) {
      if (node.isConnected !== false && (!container || container.contains?.(node) !== false) && isActiveElement(node)) {
        return true;
      }
    }
    return false;
  }

  private hasConfirmedPresence(el: Element, rec?: SentRecord): boolean {
    const container = this.resolveContainer(el);
    if (this.itemCount(el, container) > 0) return true;
    if (rec && this.hasLiveConfirmedNodes(rec, container)) return true;
    return false;
  }

  noteSent(el: Element, expected?: ExpectedFile, asyncUpload = true): void {
    const k = this.recordKey(el);
    if (!k) return;
    this.pruneOtherPages(k.page);
    this.deleted.delete(k.key);
    const existing = this.sent.get(k.key);
    this.sent.set(k.key, {
      page: k.page,
      saw: existing?.saw ?? false,
      async: asyncUpload || (existing?.async ?? false),
      file: expected ?? existing?.file,
      confirmedNodes: existing?.confirmedNodes,
    });
  }

  noteConfirmed(el: Element, expected?: ExpectedFile, confirmedNodes?: Iterable<Element>): void {
    const k = this.recordKey(el);
    if (!k) return;
    this.pruneOtherPages(k.page);
    this.deleted.delete(k.key);
    const existing = this.sent.get(k.key);
    const nodes = new Set<Element>(existing?.confirmedNodes ?? []);
    if (confirmedNodes) {
      for (const n of confirmedNodes) nodes.add(n);
    }
    this.sent.set(k.key, {
      page: k.page,
      saw: true,
      async: true,
      file: expected ?? existing?.file,
      confirmedNodes: nodes.size > 0 ? nodes : existing?.confirmedNodes,
    });
  }

  forgetSent(el: Element): void {
    const k = this.recordKey(el);
    if (!k) return;
    this.sent.delete(k.key);
  }

  wasSent(el: Element): boolean {
    const k = this.recordKey(el);
    if (!k) return false;
    const rec = this.sent.get(k.key);
    if (!rec) return false;
    if (rec.page !== k.page) {
      this.sent.delete(k.key);
      return false;
    }
    if (!rec.async) {
      // Synchronous native file inputs only hold a file while el.files is non-empty.
      if (((el as HTMLInputElement).files?.length ?? 0) > 0) return true;
      this.sent.delete(k.key);
      return false;
    }
    if (this.hasConfirmedPresence(el, rec)) {
      rec.saw = true;
      return true;
    }
    if (rec.saw) {
      this.sent.delete(k.key);
      this.deleted.add(k.key);
      return false;
    }
    return true;
  }

  wasDeleted(el: Element): boolean {
    const k = this.recordKey(el);
    if (!k) return false;
    // Calling wasSent updates deletion state when a previously seen item disappears.
    this.wasSent(el);
    return this.deleted.has(k.key);
  }

  sentFile(el: Element): ExpectedFile | null {
    const k = this.recordKey(el);
    if (!k) return null;
    const rec = this.sent.get(k.key);
    if (!rec || rec.page !== k.page) return null;
    return rec.file ?? null;
  }

  holdsAttachment(el: Element): boolean {
    if (!isFileInput(el)) return false;
    if (this.itemCount(el) > 0) return true;
    const k = this.recordKey(el);
    const rec = k ? this.sent.get(k.key) : undefined;
    if (!rec || !rec.async) return false;
    return this.wasSent(el);
  }

  verifyAttachment(el: Element, expected?: ExpectedFile): boolean {
    if (!isFileInput(el)) return false;
    const files = el.files;
    const f = files && files.length > 0 ? files[0] : undefined;

    if (f) {
      if (!expected) return true;
      return f.name === expected.name && f.size === expected.size;
    }

    // Input is empty (cleared by async upload widget or remounted by React/Workday).
    const container = this.resolveContainer(el);
    const k = this.recordKey(el);
    const rec = k ? this.sent.get(k.key) : undefined;
    const hasConfirmed = this.hasConfirmedPresence(el, rec);

    if (rec) {
      if (rec.page !== k?.page) {
        this.sent.delete(k!.key);
      } else if (hasConfirmed) {
        rec.saw = true;
        if (this.detectError(el, container) !== null && this.itemCount(el, container) === 0) return false;
        if (!expected) return true;
        const meta = rec.file ?? parseVaniFileMark(el.getAttribute?.("data-vani-file") ?? null);
        return !!meta && meta.name === expected.name && meta.size === expected.size;
      } else if (rec.saw) {
        // Previously confirmed item was deleted by the user.
        this.sent.delete(k!.key);
        this.deleted.add(k!.key);
        return false;
      }
    }

    if (!hasConfirmed) return false;
    if (this.detectError(el, container) !== null && this.itemCount(el, container) === 0) return false;
    if (!expected) return true;
    const mark = parseVaniFileMark(el.getAttribute?.("data-vani-file") ?? null);
    return !!mark && mark.name === expected.name && mark.size === expected.size;
  }

  reset(): void {
    this.sent.clear();
    this.deleted.clear();
    this.containerIds = new WeakMap<Element, number>();
    this.nextContainerId = 1;
  }
}

const COMMON_PENDING = ".spinner,[aria-busy='true'],[role='progressbar'],[class*='uploading']";
const COMMON_ITEM = ".file-name,.attached-document,[class*='file-preview']";
const COMMON_ERROR = ".error-message,[role='alert']";
const COMMON_CONTAINER = ".field,[role='group'],fieldset";

export const workdayUploadAdapter: UploadAdapter = new BaseUploadAdapter({
  id: "workday",
  alwaysAsync: true,
  portalId: "workday",
  customContainer: el => uploadRoot(el),
  pendingSelector: `[data-automation-id*='loading'],[data-automation-id*='spinner'],[data-automation-id*='progress'],[role='progressbar'],[aria-busy='true']`,
  itemSelector: `${UPLOAD_ITEM},[data-automation-id='attachment-row']`,
  errorSelector: `[data-automation-id*='error'],[data-automation-id*='Error'],[data-automation-id='validationError'],[role='alert'],.wd-error`,
  customSnapshot: container => uploadSnapshot(container),
  customConfirmed: (container, before, el) => uploadChanged(container, before.elements, el),
});

export const greenhouseUploadAdapter: UploadAdapter = new BaseUploadAdapter({
  id: "greenhouse",
  portalId: "greenhouse",
  domMatchSelector: ".file-upload,.attach-or-paste,[data-field='resume'],[data-field='cover_letter']",
  containerSelector: `[role='group'],.file-upload,.attach-or-paste,[data-field],fieldset`,
  pendingSelector: `.file-upload__loading,.loading,[class*='spinner'],[class*='progress'],${COMMON_PENDING}`,
  itemSelector: `.file-upload__filename,.file-upload__file-name,.file-upload__item,.chosen-file,[data-testid*='file-name'],[class*='uploaded-file'],${COMMON_ITEM}`,
  errorSelector: `.file-upload__error,.field-error,.helper-text--error,[class*='error-banner'],[class*='upload-error'],${COMMON_ERROR}`,
});

export const leverUploadAdapter: UploadAdapter = new BaseUploadAdapter({
  id: "lever",
  portalId: "lever",
  domMatchSelector: ".application-file-input,.resume-upload-working,.resume-upload-success,.resume-upload-fail,.lever-application",
  containerSelector: `.application-field,.application-question,${COMMON_CONTAINER}`,
  pendingSelector: `.resume-upload-working,.upload-working,${COMMON_PENDING}`,
  itemSelector: `.resume-upload-success,.resume-upload-label,.filename,[class*='upload-success'],[class*='uploaded'],${COMMON_ITEM}`,
  errorSelector: `.resume-upload-fail,.resume-upload-failure,.upload-error,[class*='upload-fail'],${COMMON_ERROR}`,
});

export const ashbyUploadAdapter: UploadAdapter = new BaseUploadAdapter({
  id: "ashby",
  portalId: "ashby",
  domMatchSelector: "[class*='ashby-upload'],[class*='ashby-application'],[data-ashby-embed]",
  containerSelector: `[class*='ashby-upload'],[class*='_fileUpload'],[class*='fieldEntry'],[role='group'],fieldset`,
  pendingSelector: `[class*='loading'],[class*='spinner'],${COMMON_PENDING}`,
  itemSelector: `[class*='filePreview'],[class*='uploadedFile'],[class*='uploaded-file'],[class*='fileName'],[class*='file-name'],[data-testid*='uploaded-file'],[data-testid*='file-item'],${COMMON_ITEM}`,
  errorSelector: `[class*='errorMessage'],[class*='error-message'],[class*='uploadError'],[class*='fieldError'],[data-testid*='error'],${COMMON_ERROR}`,
});

export const icimsUploadAdapter: UploadAdapter = new BaseUploadAdapter({
  id: "icims",
  portalId: "icims",
  domMatchSelector: ".icims-upload,.iCIMS_Upload,[class*='iCIMS_File']",
  containerSelector: `.icims-upload,.iCIMS_Upload,.iCIMS_InfoMsg_Resume,${COMMON_CONTAINER}`,
  pendingSelector: `.iCIMS_Progress,.iCIMS_Loading,${COMMON_PENDING}`,
  itemSelector: `.iCIMS_ResumeFile,.iCIMS_UploadedFile,.iCIMS_FileName,[class*='uploaded'],${COMMON_ITEM}`,
  errorSelector: `.iCIMS_ErrorMsg,.iCIMS_ErrorMsgGroup,[class*='error'],${COMMON_ERROR}`,
});

export const successFactorsUploadAdapter: UploadAdapter = new BaseUploadAdapter({
  id: "successfactors",
  portalId: "successfactors",
  domMatchSelector: ".sf-upload,.rcmApplication,[data-successfactors],[class*='sapMUC'],[class*='sapUiFileUploader']",
  containerSelector: `.sf-upload,.sapMUC,.rcmAttachment,${COMMON_CONTAINER}`,
  pendingSelector: `.sapUiLocalBusyIndicator,.sapMBusyIndicator,.sapMUCItemBusy,${COMMON_PENDING}`,
  itemSelector: `.sapMUCItem,.sapMUCFileName,.rcmAttachmentItem,[class*='uploaded'],${COMMON_ITEM}`,
  errorSelector: `.sapMMessageStripError,.sapMUCError,.rcmError,[class*='error'],${COMMON_ERROR}`,
});

export const genericUploadAdapter: UploadAdapter = new BaseUploadAdapter({
  id: "generic",
  pendingSelector: `[class*='spinner'],[class*='loading'],progress,${COMMON_PENDING}`,
  itemSelector: `${UPLOAD_ITEM},[class*='uploaded'],[data-testid*='file-item'],${COMMON_ITEM}`,
  errorSelector: `.upload-error,.file-error,.field-error,[class*='upload-error'],[class*='file-error'],[data-testid*='upload-error'],${COMMON_ERROR}`,
});

/** Ordered registry of concrete ATS adapters followed by the generic fallback. */
export const UPLOAD_ADAPTERS: readonly UploadAdapter[] = [
  workdayUploadAdapter,
  greenhouseUploadAdapter,
  leverUploadAdapter,
  ashbyUploadAdapter,
  icimsUploadAdapter,
  successFactorsUploadAdapter,
  genericUploadAdapter,
];

/** Resolve the concrete upload adapter by portal id (falling back to generic). */
export function getUploadAdapterByPortal(id: PortalId | UploadPortalId): UploadAdapter {
  for (const adapter of UPLOAD_ADAPTERS) {
    if (adapter.id === id) return adapter;
  }
  return genericUploadAdapter;
}

/** Resolve the active upload adapter for a file input (falling back safely to generic). */
export function getUploadAdapter(el: Element, doc?: Document | null, href?: string): UploadAdapter {
  for (const adapter of UPLOAD_ADAPTERS) {
    if (adapter.id === "generic") continue;
    try {
      if (adapter.matches(el, doc, href)) return adapter;
    } catch {
      // Never let a malformed DOM or mock element block fallback.
    }
  }
  return genericUploadAdapter;
}

/** Clear all per-portal adapter caches and Workday sent-file records. */
export function resetUploadAdapters(): void {
  for (const adapter of UPLOAD_ADAPTERS) adapter.reset();
  resetUploadsSent();
}

// Keep existing tests (e.g. workdayresume-runner.ts) that call wdupload.resetUploadsSent() in sync.
onUploadsReset(() => {
  for (const adapter of UPLOAD_ADAPTERS) adapter.reset();
});
