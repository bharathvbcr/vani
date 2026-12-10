// Workday's upload widget is now registered as the first adapter in uploadadapters.ts.
// Re-export the registry API here so existing callers and tests keep working unchanged.
export {
  UPLOAD_ADAPTERS,
  UPLOAD_CONFIRM_MS,
  UPLOAD_ITEM,
  type MatchedUploadAdapter,
  type UploadAdapter,
  forgetUploadSent,
  matchUploadAdapter,
  noteUploadSent,
  readsAsApplicationDoc,
  resetUploadsSent,
  uploadChanged,
  uploadItems,
  uploadRoot,
  uploadSeen,
  uploadSnapshot,
  uploadWaitMs,
  uploadWasSent,
  workdayAdapter,
} from "./uploadadapters";
