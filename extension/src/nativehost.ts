// The native messaging host identifier, kept in its own tiny module so draft.ts (imported by content.ts)
// does not pull store.ts and nativeport.ts into the content script bundle.
export const NATIVE_HOST = "dev.vbcr.vani_apply";
