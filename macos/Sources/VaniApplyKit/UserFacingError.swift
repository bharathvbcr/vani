import Foundation

/// A plain-language error ready for user-facing banners and alerts, with an optional
/// bounded technical detail string for expandable diagnostics.
public struct UserFacingError: Equatable, Sendable {
    public static let maxMessageLength = 240
    public static let maxTechnicalDetailLength = 300

    public let message: String
    public let technicalDetail: String?
    public let canRetry: Bool
    public let recoveryHint: String?

    public init(
        message: String,
        technicalDetail: String? = nil,
        canRetry: Bool = false,
        recoveryHint: String? = nil
    ) {
        self.message = DemoMode.shown(message)
        self.technicalDetail = Self.sanitizeDetail(technicalDetail.map { DemoMode.shown($0) })
        self.canRetry = canRetry
        self.recoveryHint = recoveryHint.flatMap { hint in
            let trimmed = hint.trimmingCharacters(in: .whitespacesAndNewlines)
            return trimmed.isEmpty ? nil : trimmed
        }
    }

    /// Strips control characters, collapses whitespace/newlines to single spaces, and
    /// bounds the result to `maxLength` characters so raw CLI stderr or OS errors
    /// cannot break macOS window layouts.
    public static func sanitizeDetail(
        _ raw: String?,
        maxLength: Int = maxTechnicalDetailLength
    ) -> String? {
        guard let raw, maxLength > 0 else { return nil }
        var scalars = String.UnicodeScalarView()
        var lastWasSpace = true
        for scalar in raw.unicodeScalars {
            if scalar == "\n" || scalar == "\r" || scalar == "\t" || scalar == " " {
                if !lastWasSpace {
                    scalars.append(" ")
                    lastWasSpace = true
                }
                continue
            }
            switch scalar.properties.generalCategory {
            case .control, .format, .lineSeparator, .paragraphSeparator:
                if !lastWasSpace {
                    scalars.append(" ")
                    lastWasSpace = true
                }
            default:
                scalars.append(scalar)
                lastWasSpace = false
            }
        }
        let cleaned = String(scalars).trimmingCharacters(in: .whitespaces)
        guard !cleaned.isEmpty else { return nil }
        if cleaned.count <= maxLength { return cleaned }
        return String(cleaned.prefix(maxLength))
    }
}

/// Centralized mapper converting VaniApplyKit and Foundation/Cocoa errors into
/// plain-language `UserFacingError` values with bounded technical details.
public enum UserFacingErrorMapper {
    public static let defaultFallback = "Something went wrong. Try again."

    public static func map(
        _ error: Error,
        fallback: String = defaultFallback
    ) -> UserFacingError {
        if let bank = error as? BankError {
            return mapBankError(bank, fallback: fallback)
        }
        if let edit = error as? EditError {
            return mapEditError(edit)
        }
        if let resume = error as? ResumeFailure {
            return mapResumeFailure(resume)
        }
        if let preview = error as? ResumePreviewFile.Failure {
            return mapResumePreviewFailure(preview)
        }
        if let fault = error as? ScheduleToggle.Fault {
            return mapScheduleFault(fault)
        }
        if let readError = error as? NativeMessaging.ReadError {
            return mapNativeReadError(readError)
        }
        if let loadError = error as? DraftSettings.LoadError {
            return UserFacingError(
                message: loadError.description,
                technicalDetail: loadError.reason,
                canRetry: false,
                recoveryHint: "Open Settings and save your draft settings again."
            )
        }
        if let storeError = error as? SQLiteBankStore.StoreError {
            return mapSQLiteStoreError(storeError)
        }
        if let storeFailure = error as? ResumeStore.Failure {
            let clean = sentence(storeFailure.message, fallback: "Could not access saved resumes.")
            let retryable = storeFailure.code != "bad_request" && storeFailure.code != "too_large"
            return UserFacingError(
                message: clean,
                technicalDetail: "\(storeFailure.code): \(storeFailure.message)",
                canRetry: retryable
            )
        }
        if let coverFailure = error as? CoverStore.Failure {
            let clean = sentence(coverFailure.message, fallback: "Could not access saved cover letters.")
            let retryable = coverFailure.code != "bad_request" && coverFailure.code != "too_large"
            return UserFacingError(
                message: clean,
                technicalDetail: "\(coverFailure.code): \(coverFailure.message)",
                canRetry: retryable
            )
        }
        if error is VaniCallCancelled {
            return UserFacingError(
                message: "The operation was cancelled.",
                canRetry: true
            )
        }
        if let decoding = error as? DecodingError {
            return UserFacingError(
                message: "Vani returned data in an unexpected format.",
                technicalDetail: String(describing: decoding),
                canRetry: true
            )
        }
        if let cocoa = error as? CocoaError {
            return mapCocoaError(cocoa)
        }
        return mapFallbackError(error, fallback: fallback)
    }

    /// Convenience helper returning only the plain-language message.
    public static func message(
        for error: Error,
        fallback: String = defaultFallback
    ) -> String {
        map(error, fallback: fallback).message
    }

    // MARK: - Specific mappers

    private static func mapBankError(_ error: BankError, fallback: String) -> UserFacingError {
        let raw = error.description.trimmingCharacters(in: .whitespacesAndNewlines)
        let bounded = UserFacingError.sanitizeDetail(raw, maxLength: UserFacingError.maxMessageLength)
        let message: String
        if let bounded, !bounded.isEmpty {
            message = raw.count > UserFacingError.maxMessageLength ? "\(bounded)…" : bounded
        } else {
            message = fallback
        }
        let lower = raw.lowercased()
        let code = error.code?.lowercased()

        let nonRetryableCodes: Set<String> = [
            "bad_request", "invalid", "refused", "secret", "too_large", "unsupported", "config", "settings"
        ]
        let retryableCodes: Set<String> = [
            "busy", "timeout", "stale", "no_reply", "unreadable_reply", "provider", "unavailable"
        ]

        let canRetry: Bool
        if let code, nonRetryableCodes.contains(code) {
            canRetry = false
        } else if let code, retryableCodes.contains(code) {
            canRetry = true
        } else if lower.contains("no reply")
            || lower.contains("timed out")
            || lower.contains("timeout")
            || lower.contains("busy")
            || lower.contains("locked")
            || lower.contains("temporarily unavailable")
        {
            canRetry = true
        } else if lower.contains("larger than")
            || lower.contains("not valid json")
            || lower.contains("malformed")
            || lower.contains("unknown kind")
            || lower.contains("must be an absolute path")
            || lower.contains("refused")
            || lower.contains("secret")
            || lower.contains("rebuild the app")
        {
            canRetry = false
        } else {
            // Not classified as transient: no Retry.
            canRetry = false
        }

        let hint: String?
        if code == "busy" || lower.contains("busy") || lower.contains("lock") {
            hint = "Wait a moment for the other operation to finish, then try again."
        } else if lower.contains("binary is missing") {
            hint = "Check your Vani installation and Settings paths."
        } else if lower.contains("rebuild the app") {
            hint = "Update Vani Apply to match the installed Vani CLI version."
        } else {
            hint = nil
        }

        let detail: String?
        if let code = error.code, !code.isEmpty {
            detail = "\(code): \(raw)"
        } else if raw.count > UserFacingError.maxMessageLength {
            detail = raw
        } else {
            detail = nil
        }

        return UserFacingError(
            message: message,
            technicalDetail: detail,
            canRetry: canRetry,
            recoveryHint: hint
        )
    }

    private static func mapEditError(_ error: EditError) -> UserFacingError {
        let hint: String?
        switch error {
        case .emptyQuestion: hint = "Enter the question text before saving."
        case .emptyAnswer: hint = "Enter an answer value before saving."
        case .secret: hint = "Keep passwords, government IDs, and payment details out of the answer bank."
        case .tooLong: hint = "Shorten the answer text or reduce the number of choices."
        case .duplicate: hint = "Find and edit the existing answer in the Answers tab."
        case .full: hint = "Delete unused answers to make room for new ones."
        }
        return UserFacingError(
            message: error.description,
            canRetry: false,
            recoveryHint: hint
        )
    }

    private static func mapResumeFailure(_ failure: ResumeFailure) -> UserFacingError {
        let cleanDetail = UserFacingError.sanitizeDetail(failure.message) ?? ""
        let paid = failure.cost != nil
        let message: String
        var canRetry = false
        var hint: String? = nil

        switch failure.code {
        case "cancelled":
            message = paid
                ? "Stopped after the model responded."
                : "The resume step was cancelled."
            canRetry = !paid
        case "bad_request":
            message = cleanDetail.isEmpty
                ? "Vani did not accept the resume request."
                : "Vani did not accept the resume request: \(cleanDetail)"
        case "unknown_key":
            message = "Vani no longer has this posting in its ledger."
            hint = "Refresh the Jobs list and try again."
        case "no_llm", "no_model":
            message = "No language model is configured for Resume Studio."
            hint = "Check your model settings in Settings."
        case "no_key":
            message = "No API key is available for this model."
            hint = "Add the key in Settings, then try again."
        case "cap_reached":
            message = "Today's spending cap has been reached."
            hint = "Try again tomorrow or adjust decide.daily_usd.llm in Vani's config."
        case "provider":
            message = "The model provider could not be reached or did not answer in time."
            canRetry = !paid
        case "timeout":
            message = "The resume operation timed out before finishing."
            canRetry = !paid
        case "refused":
            message = "The model declined this resume request. Nothing was saved."
        case "busy":
            message = "Another resume operation is already running."
            canRetry = !paid
            hint = "Wait for it to finish, then try again."
        case "store":
            message = "Vani could not read or save the resume version."
            canRetry = !paid
        case "config":
            message = "Vani's configuration cannot be used for this resume step."
            hint = "Check your Vani config path in Settings."
        case "account":
            message = "Could not start Vani with the selected Anthropic account."
            hint = "Check the Anthropic account in Settings or run `anthropic-account doctor`."
        case "keychain":
            message = cleanDetail.isEmpty ? "Could not read credentials from the Keychain." : cleanDetail
            canRetry = !paid
        case "settings":
            message = "Vani Apply's draft settings could not be read."
            hint = "Open Settings and save your draft settings again."
        case "render":
            message = cleanDetail.isEmpty ? "Could not render the resume preview." : sentence(cleanDetail, fallback: "Could not render the resume preview.")
            canRetry = !paid
        case "bind":
            message = cleanDetail.isEmpty ? "Could not save the resume copy for your browsers." : sentence(cleanDetail, fallback: "Could not save the resume copy for your browsers.")
            canRetry = !paid
        case "too_large", "no_reply", "unreadable_reply":
            message = cleanDetail.isEmpty ? "Vani's reply could not be read." : sentence(cleanDetail, fallback: "Vani's reply could not be read.")
            canRetry = !paid
        default:
            message = cleanDetail.isEmpty
                ? "The resume operation failed."
                : sentence(cleanDetail, fallback: "The resume operation failed.")
            canRetry = false
        }

        let detail = cleanDetail.isEmpty ? failure.code : "\(failure.code): \(cleanDetail)"
        return UserFacingError(
            message: message,
            technicalDetail: detail,
            canRetry: canRetry,
            recoveryHint: hint
        )
    }

    private static func mapResumePreviewFailure(_ failure: ResumePreviewFile.Failure) -> UserFacingError {
        let message = sentence(failure.message, fallback: "The resume preview could not be loaded.")
        return UserFacingError(
            message: message,
            technicalDetail: failure.message,
            canRetry: true,
            recoveryHint: "Render the preview again."
        )
    }

    private static func mapScheduleFault(_ fault: ScheduleToggle.Fault) -> UserFacingError {
        switch fault {
        case .jobMissing:
            return UserFacingError(
                message: fault.text,
                canRetry: true,
                recoveryHint: "Toggle the schedule on again to register the login item."
            )
        case .alreadyRegistered:
            return UserFacingError(
                message: fault.text,
                canRetry: false,
                recoveryHint: "Check Login Items in System Settings if the schedule is not running."
            )
        case let .message(text):
            let clean = sentence(text, fallback: "Could not update the background schedule.")
            return UserFacingError(
                message: clean,
                technicalDetail: text,
                canRetry: true,
                recoveryHint: "Check Login Items in System Settings."
            )
        }
    }

    private static func mapNativeReadError(_ error: NativeMessaging.ReadError) -> UserFacingError {
        switch error {
        case .truncated:
            return UserFacingError(
                message: "The browser connection closed before the message finished.",
                technicalDetail: "NativeMessaging.ReadError.truncated",
                canRetry: true,
                recoveryHint: "Reload the extension and try again."
            )
        case let .tooLarge(bytes):
            return UserFacingError(
                message: "The browser sent a message that was too large to process.",
                technicalDetail: "NativeMessaging.ReadError.tooLarge(\(bytes) bytes)",
                canRetry: false
            )
        }
    }

    private static func mapSQLiteStoreError(_ error: SQLiteBankStore.StoreError) -> UserFacingError {
        let detail = error.description
        switch error {
        case .openFailed:
            return UserFacingError(
                message: "Could not open the answer bank database.",
                technicalDetail: detail,
                canRetry: true,
                recoveryHint: "Make sure Vani Apply has permission to access its data folder."
            )
        case .executeFailed:
            return UserFacingError(
                message: "Could not update the answer bank database.",
                technicalDetail: detail,
                canRetry: true
            )
        case .prepareFailed:
            return UserFacingError(
                message: "Could not query the answer bank database.",
                technicalDetail: detail,
                canRetry: true
            )
        case .busy:
            return UserFacingError(
                message: "The answer bank is busy in another process. Try again in a moment.",
                technicalDetail: detail,
                canRetry: true
            )
        case .conflict:
            return UserFacingError(
                message: "The answer bank changed in another browser while saving. Try again.",
                technicalDetail: detail,
                canRetry: true
            )
        case .corrupt:
            return UserFacingError(
                message: "The answer bank database could not be read and may be damaged.",
                technicalDetail: detail,
                canRetry: false,
                recoveryHint: "Move the unreadable bank aside to start fresh, or restore a backup."
            )
        }
    }

    private static func mapCocoaError(_ error: CocoaError) -> UserFacingError {
        let ns = error as NSError
        let detail = "\(ns.domain) (\(ns.code)): \(ns.localizedDescription)"
        switch error.code {
        case .fileReadNoSuchFile, .fileNoSuchFile:
            return UserFacingError(
                message: "The file could not be found.",
                technicalDetail: detail,
                canRetry: false,
                recoveryHint: "Check that the file still exists and try again."
            )
        case .fileReadNoPermission, .fileWriteNoPermission:
            return UserFacingError(
                message: "Vani Apply does not have permission to access this file.",
                technicalDetail: detail,
                canRetry: false,
                recoveryHint: "Check file permissions in Finder or System Settings."
            )
        case .fileWriteOutOfSpace:
            return UserFacingError(
                message: "There is not enough disk space to save the file.",
                technicalDetail: detail,
                canRetry: true,
                recoveryHint: "Free up disk space and try again."
            )
        case .fileWriteVolumeReadOnly:
            return UserFacingError(
                message: "The destination folder is read-only and cannot be modified.",
                technicalDetail: detail,
                canRetry: false
            )
        case .fileReadCorruptFile, .propertyListReadCorrupt:
            return UserFacingError(
                message: "The file is damaged or not in the expected format.",
                technicalDetail: detail,
                canRetry: false
            )
        case .fileLocking:
            return UserFacingError(
                message: "The file is locked by another process. Try again in a moment.",
                technicalDetail: detail,
                canRetry: true
            )
        case .userCancelled:
            return UserFacingError(
                message: "The operation was cancelled.",
                technicalDetail: detail,
                canRetry: false
            )
        default:
            return UserFacingError(
                message: "A file or system operation failed.",
                technicalDetail: detail,
                canRetry: false
            )
        }
    }

    /// Errors no mapper above recognises. Only the classified transient cases (network, POSIX busy /
    /// timed out / out of space) offer Retry; everything else defaults to `canRetry: false`, so Retry
    /// never re-runs an action whose failure nobody understood.
    private static func mapFallbackError(_ error: Error, fallback: String) -> UserFacingError {
        let ns = error as NSError
        let nsDetail = "\(ns.domain) (\(ns.code)): \(ns.localizedDescription)"

        if ns.domain == NSURLErrorDomain {
            let msg: String
            switch ns.code {
            case NSURLErrorTimedOut:
                msg = "The request timed out. Check your connection and try again."
            case NSURLErrorNotConnectedToInternet, NSURLErrorNetworkConnectionLost:
                msg = "No internet connection is available. Reconnect and try again."
            case NSURLErrorCancelled:
                msg = "The request was cancelled."
            default:
                msg = "A network request failed. Try again."
            }
            return UserFacingError(
                message: msg,
                technicalDetail: nsDetail,
                canRetry: ns.code != NSURLErrorCancelled
            )
        }

        if ns.domain == NSPOSIXErrorDomain {
            switch Int32(ns.code) {
            case ENOENT:
                return UserFacingError(
                    message: "The file or folder could not be found.",
                    technicalDetail: nsDetail,
                    canRetry: false
                )
            case EACCES, EPERM:
                return UserFacingError(
                    message: "Vani Apply does not have permission to complete this operation.",
                    technicalDetail: nsDetail,
                    canRetry: false
                )
            case ENOSPC:
                return UserFacingError(
                    message: "There is not enough disk space to complete this operation.",
                    technicalDetail: nsDetail,
                    canRetry: true
                )
            case EBUSY, EAGAIN:
                return UserFacingError(
                    message: "A required resource is temporarily busy. Try again in a moment.",
                    technicalDetail: nsDetail,
                    canRetry: true
                )
            case ETIMEDOUT:
                return UserFacingError(
                    message: "The operation timed out. Try again.",
                    technicalDetail: nsDetail,
                    canRetry: true
                )
            default:
                return UserFacingError(
                    message: fallback,
                    technicalDetail: nsDetail,
                    canRetry: false
                )
            }
        }

        // If the error is a Swift CustomStringConvertible type (not an NSError dump),
        // use its clean description as the message.
        if !(type(of: error) is NSError.Type), let convertible = error as? CustomStringConvertible {
            let clean = UserFacingError.sanitizeDetail(convertible.description) ?? ""
            if !clean.isEmpty, !looksLikeRawDump(clean) {
                return UserFacingError(
                    message: clean,
                    technicalDetail: convertible.description.count > UserFacingError.maxTechnicalDetailLength ? convertible.description : nil,
                    canRetry: false
                )
            }
        }

        let localized = UserFacingError.sanitizeDetail(ns.localizedDescription) ?? ""
        if !localized.isEmpty, !looksLikeRawDump(localized), !localized.hasPrefix("The operation couldn\u{2019}t be completed.") {
            return UserFacingError(
                message: localized,
                technicalDetail: nsDetail,
                canRetry: false
            )
        }

        return UserFacingError(
            message: fallback,
            technicalDetail: nsDetail,
            canRetry: false
        )
    }

    private static func sentence(_ raw: String, fallback: String) -> String {
        guard let clean = UserFacingError.sanitizeDetail(raw), !clean.isEmpty else {
            return fallback
        }
        guard let first = clean.first else { return fallback }
        let capitalized = String(first).uppercased() + clean.dropFirst()
        if capitalized.hasSuffix(".") || capitalized.hasSuffix("!") || capitalized.hasSuffix("?") {
            return capitalized
        }
        return capitalized + "."
    }

    private static func looksLikeRawDump(_ text: String) -> Bool {
        text.contains("Error Domain=") || (text.contains("(") && text.contains(": ") && text.contains(")"))
    }
}
