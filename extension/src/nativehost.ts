// Shared native-messaging host identifier and transport contract.
// Kept side-effect-free so content.js and popup.js can import it without pulling in store.ts or nativeport.ts.

export const NATIVE_HOST = "dev.vbcr.vani_apply";

/** Sends one JSON request to the native host and resolves with its JSON reply; rejects when the host cannot be reached.
 *  `timeoutMs`, when a caller passes it, is that call's deadline only. It is never a field of `msg`. */
export type Transport = (msg: object, timeoutMs?: number) => Promise<unknown>;
