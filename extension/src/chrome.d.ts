// The slice of the Chrome extension API this extension uses. Declared here
// instead of adding @types/chrome as a dependency.
/** Replaced by build.ts (Bun.build define) with YYYYMMDD-<sha7>, or "". Absent when unbundled (tests): read it only through typeof. */
declare const VANI_BUILD_ID: string;
/** Replaced by build.ts (Bun.build define): true only in the --store (Chrome Web Store, autofill-only) build. Absent when unbundled, so read it as `(typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD)`, written inline at each use: Bun folds that to a constant and drops the dead branch only within one module (an imported const is not folded). */
declare const VANI_STORE_BUILD: boolean;

declare namespace chrome {
  namespace runtime {
    /** `tab` is absent for an extension page such as the popup; `frameId` is 0 for a tab's top frame. */
    interface MessageSender { tab?: { id?: number; url?: string }; frameId?: number; url?: string; origin?: string }
    const lastError: { message?: string } | undefined;
    function sendMessage<T = unknown>(message: unknown): Promise<T>;
    /** The absolute URL of a file in this extension ("" gives its root, chrome-extension://<id>/). */
    function getURL(path: string): string;
    /** This extension's manifest; only `version` is read. */
    function getManifest(): { version: string };
    /** Callback form only: Chrome does not return a promise from this call. The reply is whatever JSON the host sent: check it before use. */
    function sendNativeMessage(application: string, message: object, cb: (response: unknown) => void): void;
    /** A long-lived native port. While it is open Chrome keeps the service worker alive (Chrome 105+). */
    interface Port {
      postMessage(message: object): void;
      disconnect(): void;
      onMessage: { addListener(cb: (message: unknown) => void): void };
      onDisconnect: { addListener(cb: () => void): void };
    }
    function connectNative(application: string): Port;
    /**
     * `message` is whatever another part of the extension sent: check it (messages.ts) before use. Return true only when
     * sendResponse will be called later; Chrome then holds the sender's port open until it is.
     */
    const onMessage: {
      addListener(cb: (message: unknown, sender: MessageSender, sendResponse: (response?: unknown) => void) => boolean): void;
    };
    const onStartup: { addListener(cb: () => void): void } | undefined;
    const onInstalled: { addListener(cb: (details: { reason: string }) => void): void } | undefined;
  }
  namespace permissions {
    interface Permissions { permissions?: string[]; origins?: string[] }
    function contains(permissions: Permissions): Promise<boolean>;
    function request(permissions: Permissions): Promise<boolean>;
    function remove(permissions: Permissions): Promise<boolean>;
    function getAll(): Promise<Permissions>;
    const onRemoved: { addListener(cb: (permissions: Permissions) => void): void } | undefined;
    const onAdded: { addListener(cb: (permissions: Permissions) => void): void } | undefined;
  }
  namespace storage {
    const local: {
      get(keys: string | string[]): Promise<Record<string, unknown>>;
      set(items: Record<string, unknown>): Promise<void>;
      remove(keys: string | string[]): Promise<void>;
    };
    /** In memory for the browser session, kept across the worker being stopped. Absent in older browsers. */
    const session: {
      get(keys: string | string[]): Promise<Record<string, unknown>>;
      set(items: Record<string, unknown>): Promise<void>;
      remove(keys: string | string[]): Promise<void>;
    } | undefined;
  }
  namespace tabs {
    /** `url` and `title` are present for the active tab once the user has opened the popup (activeTab) or on a matched host. */
    interface Tab { id?: number; url?: string; title?: string }
    function query(q: { active: boolean; currentWindow: boolean }): Promise<Tab[]>;
    /** The tab's own URL. Throws when the tab is gone. */
    function get(tabId: number): Promise<Tab>;
    /** Opens a new tab at `url`; needs no permission. */
    function create(p: { url: string; active?: boolean }): Promise<Tab>;
    /** Without `frameId` every frame with a listener receives it and the promise takes the first reply; frames.ts always names one. */
    function sendMessage<T = unknown>(tabId: number, message: unknown, options?: { frameId?: number }): Promise<T>;
    const onUpdated: { addListener(cb: (tabId: number, changeInfo: { status?: string; url?: string }) => void): void };
    const onRemoved: { addListener(cb: (tabId: number) => void): void };
  }
  /** The toolbar button; a badge marks a tab with a question waiting. May be absent (Safari). */
  const action: {
    setBadgeText(d: { tabId: number; text: string }): Promise<void>;
    setBadgeBackgroundColor(d: { tabId: number; color: string }): Promise<void>;
    /** The badge text on one tab, so a temporary "PDF" is not cleared over a question that is waiting. */
    getBadgeText(d: { tabId: number }): Promise<string>;
  } | undefined;
  namespace scripting {
    /** One entry per frame the script ran in; `result` is the function's return value (a returned promise is awaited). */
    interface InjectionResult<T> { frameId: number; result?: T }
    interface RegisteredContentScript {
      id: string;
      matches?: string[];
      js?: string[];
      runAt?: "document_start" | "document_end" | "document_idle";
      allFrames?: boolean;
      persistAcrossSessions?: boolean;
    }
    function executeScript(d: { target: { tabId: number; allFrames?: boolean; frameIds?: number[] }; files: string[] }): Promise<InjectionResult<unknown>[]>;
    function executeScript<T>(d: { target: { tabId: number; allFrames?: boolean; frameIds?: number[] }; func: () => T | Promise<T> }): Promise<InjectionResult<T>[]>;
    function getRegisteredContentScripts(filter?: { ids?: string[] }): Promise<RegisteredContentScript[]>;
    function registerContentScripts(scripts: RegisteredContentScript[]): Promise<void>;
    function unregisterContentScripts(filter?: { ids?: string[] }): Promise<void>;
  }
  namespace commands {
    const onCommand: { addListener(cb: (command: string) => void): void };
  }
  /** Chrome 88+ isolated-world DOM helper for traversing closed shadow roots without extra permissions. */
  const dom: {
    openOrClosedShadowRoot?(element: Element): ShadowRoot | null;
  } | undefined;
}

/** Present in Safari (and Firefox); absent in Chrome. Promise-based. */
declare var browser: {
  runtime?: { sendNativeMessage?(application: string, message: object): Promise<unknown> };
  dom?: { openOrClosedShadowRoot?(element: Element): ShadowRoot | null };
} | undefined;
