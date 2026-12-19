// Browser-local attachment storage for browser-only mode (`storageMode() === "browser"`).
// Stores per-posting resume PDFs (up to MAX_RESUME_BYTES) and cover letters (text + optional PDF)
// in chrome.storage.local under bounded LRU maps, without logging file names or PDF bytes.
import { isRecord } from "./guards";
import { MAX_RESUME_BYTES, checkResumeFile, checkResumeName, fromBase64, isPdf } from "./resume";

export const BROWSER_RESUMES_KEY = "vani.browserResumes";
export const BROWSER_COVERS_KEY = "vani.browserCovers";
const MAX_ENTRIES = 16;
const MAX_COVER_BODY_CHARS = 64 * 1024;

export interface BrowserLocalArea {
  get(keys: string | string[]): Promise<Record<string, unknown>>;
  set(items: Record<string, unknown>): Promise<void>;
  remove?(keys: string | string[]): Promise<void>;
}

export interface StoredBrowserResume { name: string; pdf: string; bytes: number; pickedAt: string }
export interface StoredBrowserCover { name: string; body: string; pdf?: string; bytes?: number; pickedAt: string }

function putBounded<T>(map: Record<string, T>, key: string, value: T): Record<string, T> {
  const next: Record<string, T> = {};
  for (const [k, v] of Object.entries(map)) if (k !== key) next[k] = v;
  next[key] = value;
  const keys = Object.keys(next);
  while (keys.length > MAX_ENTRIES) delete next[keys.shift()!];
  return next;
}

function validResume(e: unknown): StoredBrowserResume | null {
  if (!isRecord(e)) return null;
  const c = checkResumeFile(e.name, e.pdf);
  if ("error" in c) return null;
  return { name: c.name, pdf: e.pdf as string, bytes: c.bytes.length, pickedAt: typeof e.pickedAt === "string" ? e.pickedAt.slice(0, 40) : "" };
}

function validCover(e: unknown): StoredBrowserCover | null {
  if (!isRecord(e)) return null;
  const body = typeof e.body === "string" ? e.body.slice(0, MAX_COVER_BODY_CHARS) : "";
  if (!body.trim()) return null;
  const name = checkResumeName(e.name) ?? "Cover_Letter.pdf";
  const pickedAt = typeof e.pickedAt === "string" ? e.pickedAt.slice(0, 40) : "";
  if (typeof e.pdf === "string" && e.pdf !== "") {
    const d = fromBase64(e.pdf);
    if (!d || !isPdf(d) || d.length > MAX_RESUME_BYTES) return null;
    return { name, body, pdf: e.pdf, bytes: d.length, pickedAt };
  }
  return { name, body, pickedAt };
}

export function createBrowserAttachmentStore(area?: BrowserLocalArea, now: () => Date = () => new Date()) {
  const local = (): BrowserLocalArea | null => area ?? (typeof chrome !== "undefined" && chrome.storage?.local ? chrome.storage.local : null);
  const load = async <T>(k: string): Promise<Record<string, T>> => {
    const a = local();
    const raw = a ? (await a.get(k))[k] : undefined;
    return isRecord(raw) ? { ...(raw as Record<string, T>) } : {};
  };
  const save = async (k: string, map: unknown): Promise<void> => {
    const a = local();
    if (!a) throw new Error("browser storage is unavailable");
    await a.set({ [k]: map });
  };

  async function resumeOp(op: object): Promise<unknown> {
    const rec = isRecord(op) ? op : null;
    const kind = typeof rec?.op === "string" ? rec.op : "";
    const key = typeof rec?.key === "string" ? rec.key : "";
    try {
      if (kind === "resumeGet" || kind === "resumeInfo") {
        if (!key) return { found: false };
        const e = validResume((await load<StoredBrowserResume>(BROWSER_RESUMES_KEY))[key]);
        if (!e) return { found: false };
        return kind === "resumeInfo" ? { found: true, name: e.name, bytes: e.bytes, pickedAt: e.pickedAt } : { found: true, ...e };
      }
      if (kind === "resumePut") {
        if (!key) return { error: "no job address", code: "bad_request" };
        const c = checkResumeFile(rec?.name, rec?.pdf);
        if ("error" in c) return c;
        const pickedAt = now().toISOString();
        const entry: StoredBrowserResume = { name: c.name, pdf: rec?.pdf as string, bytes: c.bytes.length, pickedAt };
        await save(BROWSER_RESUMES_KEY, putBounded(await load<StoredBrowserResume>(BROWSER_RESUMES_KEY), key, entry));
        return { ok: true, name: entry.name, bytes: entry.bytes, pickedAt };
      }
      if (kind === "resumeDelete") {
        if (key) {
          const map = await load<StoredBrowserResume>(BROWSER_RESUMES_KEY);
          if (key in map) { delete map[key]; await save(BROWSER_RESUMES_KEY, map); }
        }
        return { ok: true };
      }
      return { error: "unknown op", code: "bad_request" };
    } catch (e) { return { error: e instanceof Error ? e.message : String(e) }; }
  }

  async function coverOp(op: object): Promise<unknown> {
    const rec = isRecord(op) ? op : null;
    const kind = typeof rec?.op === "string" ? rec.op : "";
    const key = typeof rec?.key === "string" ? rec.key : "";
    try {
      if (kind === "coverGet" || kind === "coverInfo") {
        if (!key) return { found: false };
        const e = validCover((await load<StoredBrowserCover>(BROWSER_COVERS_KEY))[key]);
        if (!e) return { found: false };
        return kind === "coverInfo"
          ? { found: true, name: e.name, ...(e.bytes !== undefined ? { bytes: e.bytes } : {}), pickedAt: e.pickedAt }
          : { found: true, name: e.name, body: e.body, ...(e.pdf ? { pdf: e.pdf, bytes: e.bytes } : {}), pickedAt: e.pickedAt };
      }
      if (kind === "coverPut") {
        if (!key) return { error: "no job address", code: "bad_request" };
        const body = typeof rec?.body === "string" ? rec.body.slice(0, MAX_COVER_BODY_CHARS) : "";
        if (!body.trim()) return { error: "cover letter text is empty", code: "bad_request" };
        const name = checkResumeName(rec?.name) ?? "Cover_Letter.pdf";
        let pdf: string | undefined, bytes: number | undefined;
        if (typeof rec?.pdf === "string" && rec.pdf !== "") {
          const c = checkResumeFile(name, rec.pdf);
          if ("error" in c) return c;
          pdf = rec.pdf; bytes = c.bytes.length;
        }
        const pickedAt = now().toISOString();
        const entry: StoredBrowserCover = { name, body, ...(pdf ? { pdf, bytes } : {}), pickedAt };
        await save(BROWSER_COVERS_KEY, putBounded(await load<StoredBrowserCover>(BROWSER_COVERS_KEY), key, entry));
        return { ok: true, name, ...(bytes !== undefined ? { bytes } : {}), pickedAt };
      }
      if (kind === "coverDelete") {
        if (key) {
          const map = await load<StoredBrowserCover>(BROWSER_COVERS_KEY);
          if (key in map) { delete map[key]; await save(BROWSER_COVERS_KEY, map); }
        }
        return { ok: true };
      }
      return { error: "unknown op", code: "bad_request" };
    } catch (e) { return { error: e instanceof Error ? e.message : String(e) }; }
  }

  return { resumeOp, coverOp };
}
