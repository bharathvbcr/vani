// Runtime loader for packaged LICENSE and NOTICE files staged by scripts/compliance.sh.
// Never duplicates legal text in source code; always fetches the bundled artifacts.

export const BUNDLED_LEGAL_FILES = ["NOTICE", "LICENSE"] as const;
export type BundledLegalFile = (typeof BUNDLED_LEGAL_FILES)[number];

export interface BundledLegalDocs {
  notice: string;
  license: string;
}

export type LegalDocsResult =
  | { ok: true; docs: BundledLegalDocs }
  | { ok: false; error: string };

type FetchLike = (input: string) => Promise<{ ok: boolean; status: number; text(): Promise<string> }>;

async function fetchBundledFile(
  name: BundledLegalFile,
  getURL: (path: string) => string,
  fetchFn: FetchLike,
): Promise<string> {
  const url = getURL(name);
  const res = await fetchFn(url);
  if (!res.ok) {
    throw new Error(`Could not load packaged ${name} (HTTP ${res.status})`);
  }
  const text = await res.text();
  if (!text.trim()) {
    throw new Error(`Packaged ${name} is empty`);
  }
  return text;
}

/** Loads the packaged NOTICE and LICENSE files at runtime from the extension bundle. */
export async function loadBundledLegalDocs(
  getURL: (path: string) => string = (p) => chrome.runtime.getURL(p),
  fetchFn: FetchLike = (url) => fetch(url),
): Promise<LegalDocsResult> {
  try {
    const [notice, license] = await Promise.all([
      fetchBundledFile("NOTICE", getURL, fetchFn),
      fetchBundledFile("LICENSE", getURL, fetchFn),
    ]);
    return { ok: true, docs: { notice, license } };
  } catch (e) {
    return { ok: false, error: e instanceof Error ? e.message : String(e) };
  }
}
