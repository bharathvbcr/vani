import Foundation
import XCTest
@testable import VaniApplyKit

final class UserFacingErrorTests: XCTestCase {
    func testSanitizeDetailBoundsTo300CharsAndStripsControlCharacters() {
        let noisy = "line1\n\tline2\u{0007}\u{001B}[31mred\u{0000}text"
        let cleaned = UserFacingError.sanitizeDetail(noisy)
        XCTAssertEqual(cleaned, "line1 line2 [31mred text")

        let huge = String(repeating: "x", count: 500)
        let err = UserFacingError(message: "Failed.", technicalDetail: huge, canRetry: true)
        XCTAssertEqual(err.technicalDetail?.count, UserFacingError.maxTechnicalDetailLength)
        XCTAssertEqual(UserFacingError.maxTechnicalDetailLength, 300)

        let whitespaceOnly = UserFacingError(message: "Failed.", technicalDetail: "  \n\t\r  ")
        XCTAssertNil(whitespaceOnly.technicalDetail)
    }

    func testCustomStringConvertibleConformancesAvoidRawStructDumps() {
        let resumeFailure = ResumeFailure(code: "timeout", message: "timed out")
        XCTAssertEqual(String(describing: resumeFailure), "timed out")
        let emptyResumeFailure = ResumeFailure(code: "timeout", message: "")
        XCTAssertEqual(String(describing: emptyResumeFailure), "Resume operation failed (timeout).")

        let previewFailure = ResumePreviewFile.Failure(message: "the preview page could not be opened")
        XCTAssertEqual(String(describing: previewFailure), "the preview page could not be opened")

        XCTAssertEqual(String(describing: ScheduleToggle.Fault.jobMissing), "The schedule agent is not registered.")
        XCTAssertEqual(String(describing: ScheduleToggle.Fault.alreadyRegistered), "The schedule agent is already registered.")
        XCTAssertEqual(String(describing: ScheduleToggle.Fault.message("Approval required.")), "Approval required.")

        XCTAssertEqual(
            String(describing: NativeMessaging.ReadError.truncated),
            "The browser connection closed before the message finished."
        )
        XCTAssertTrue(String(describing: NativeMessaging.ReadError.tooLarge(9999)).contains("9999"))
    }

    func testMapBankErrorPreservesPlainMessageAndClassifiesRetryability() {
        let transient = UserFacingErrorMapper.map(BankError("fake vani: no reply for jobs mark"))
        XCTAssertEqual(transient.message, "fake vani: no reply for jobs mark")
        XCTAssertTrue(transient.canRetry)

        let busy = UserFacingErrorMapper.map(BankError("store busy", code: "busy"))
        XCTAssertEqual(busy.message, "store busy")
        XCTAssertTrue(busy.canRetry)
        XCTAssertNotNil(busy.recoveryHint)
        XCTAssertEqual(busy.technicalDetail, "busy: store busy")

        let oversized = UserFacingErrorMapper.map(BankError("bank file is larger than 50000000 bytes"))
        XCTAssertEqual(oversized.message, "bank file is larger than 50000000 bytes")
        XCTAssertFalse(oversized.canRetry)
    }

    func testMapEditErrorIsNonRetryableWithPlainMessage() {
        let mapped = UserFacingErrorMapper.map(EditError.duplicate("city"))
        XCTAssertEqual(mapped.message, EditError.duplicate("city").description)
        XCTAssertFalse(mapped.canRetry)
        XCTAssertNotNil(mapped.recoveryHint)
    }

    func testMapResumeFailureRespectsPaidGuardrail() {
        let unpaidTimeout = UserFacingErrorMapper.map(ResumeFailure(code: "timeout", message: "timed out"))
        XCTAssertTrue(unpaidTimeout.canRetry)
        XCTAssertTrue(unpaidTimeout.message.contains("timed out"))
        XCTAssertEqual(unpaidTimeout.technicalDetail, "timeout: timed out")

        let paidCost = ResumeCost(usd: 0.05, complete: true, turns: 1)
        let paidTimeout = UserFacingErrorMapper.map(ResumeFailure(code: "timeout", message: "timed out", cost: paidCost))
        XCTAssertFalse(paidTimeout.canRetry, "Paid model failures must not be marked auto-retryable")

        let cap = UserFacingErrorMapper.map(ResumeFailure(code: "cap_reached", message: "cap hit"))
        XCTAssertFalse(cap.canRetry)
        XCTAssertNotNil(cap.recoveryHint)
    }

    func testMapResumePreviewFileFailure() {
        let mapped = UserFacingErrorMapper.map(ResumePreviewFile.Failure(message: "the preview page is empty or too large"))
        XCTAssertEqual(mapped.message, "The preview page is empty or too large.")
        XCTAssertTrue(mapped.canRetry)
        XCTAssertEqual(mapped.technicalDetail, "the preview page is empty or too large")
    }

    func testMapScheduleToggleFault() {
        let missing = UserFacingErrorMapper.map(ScheduleToggle.Fault.jobMissing)
        XCTAssertEqual(missing.message, "The schedule agent is not registered.")
        XCTAssertTrue(missing.canRetry)
        XCTAssertNotNil(missing.recoveryHint)

        let already = UserFacingErrorMapper.map(ScheduleToggle.Fault.alreadyRegistered)
        XCTAssertEqual(already.message, "The schedule agent is already registered.")
        XCTAssertFalse(already.canRetry)
    }

    func testMapNativeMessagingReadError() {
        let truncated = UserFacingErrorMapper.map(NativeMessaging.ReadError.truncated)
        XCTAssertEqual(truncated.message, "The browser connection closed before the message finished.")
        XCTAssertTrue(truncated.canRetry)
        XCTAssertNotNil(truncated.recoveryHint)

        let tooLarge = UserFacingErrorMapper.map(NativeMessaging.ReadError.tooLarge(2_000_000))
        XCTAssertEqual(tooLarge.message, "The browser sent a message that was too large to process.")
        XCTAssertFalse(tooLarge.canRetry)
        XCTAssertTrue(tooLarge.technicalDetail?.contains("2000000") == true)
    }

    func testMapDraftSettingsLoadError() {
        let loadErr = DraftSettings.LoadError(reason: "not valid settings JSON")
        let mapped = UserFacingErrorMapper.map(loadErr)
        XCTAssertTrue(mapped.message.contains("not valid settings JSON"))
        XCTAssertFalse(mapped.canRetry)
        XCTAssertEqual(mapped.technicalDetail, "not valid settings JSON")
        XCTAssertNotNil(mapped.recoveryHint)
    }

    func testMapSQLiteBankStoreError() {
        let busy = UserFacingErrorMapper.map(SQLiteBankStore.StoreError.busy("database is locked"))
        XCTAssertEqual(busy.message, "The answer bank is busy in another process. Try again in a moment.")
        XCTAssertTrue(busy.canRetry)
        XCTAssertEqual(busy.technicalDetail, "SQLite busy: database is locked")

        let corrupt = UserFacingErrorMapper.map(SQLiteBankStore.StoreError.corrupt("malformed page"))
        XCTAssertFalse(corrupt.canRetry)
        XCTAssertNotNil(corrupt.recoveryHint)
        XCTAssertEqual(corrupt.technicalDetail, "SQLite corrupt: malformed page")
    }

    func testMapCocoaErrorAndNSErrorProducePlainSentencesWithBoundedDetail() {
        let notFound = CocoaError(.fileReadNoSuchFile)
        let mappedCocoa = UserFacingErrorMapper.map(notFound)
        XCTAssertEqual(mappedCocoa.message, "The file could not be found.")
        XCTAssertFalse(mappedCocoa.canRetry)
        XCTAssertNotNil(mappedCocoa.technicalDetail)
        XCTAssertFalse(mappedCocoa.message.contains("Error Domain="))

        let noSpace = CocoaError(.fileWriteOutOfSpace)
        let mappedSpace = UserFacingErrorMapper.map(noSpace)
        XCTAssertEqual(mappedSpace.message, "There is not enough disk space to save the file.")
        XCTAssertTrue(mappedSpace.canRetry)

        let longDesc = String(repeating: "stderr ", count: 100) + "\n\u{0007}end"
        let nsErr = NSError(
            domain: "com.example.custom",
            code: 42,
            userInfo: [NSLocalizedDescriptionKey: "The operation couldn\u{2019}t be completed. \(longDesc)"]
        )
        let mappedNS = UserFacingErrorMapper.map(nsErr)
        XCTAssertEqual(mappedNS.message, UserFacingErrorMapper.defaultFallback)
        XCTAssertFalse(mappedNS.canRetry, "an unclassified NSError is not known to be transient")
        XCTAssertNotNil(mappedNS.technicalDetail)
        XCTAssertLessThanOrEqual(mappedNS.technicalDetail?.count ?? 0, UserFacingError.maxTechnicalDetailLength)
        XCTAssertFalse(mappedNS.technicalDetail?.contains("\n") ?? true)
        XCTAssertFalse(mappedNS.technicalDetail?.contains("\u{0007}") ?? true)
    }

    func testMapLongBankErrorBoundsDisplayedMessage() {
        let longRaw = String(repeating: "stderr line\n\u{0007}", count: 40)
        let mapped = UserFacingErrorMapper.map(BankError(longRaw))
        XCTAssertLessThanOrEqual(mapped.message.count, UserFacingError.maxMessageLength + 1)
        XCTAssertTrue(mapped.message.hasSuffix("…"))
        XCTAssertFalse(mapped.message.contains("\n"))
        XCTAssertFalse(mapped.message.contains("\u{0007}"))
        XCTAssertNotNil(mapped.technicalDetail)
        XCTAssertLessThanOrEqual(mapped.technicalDetail?.count ?? 0, UserFacingError.maxTechnicalDetailLength)
    }

    private struct OpaqueFailure: Error, CustomStringConvertible {
        var description: String { "the widget could not be frobbed" }
    }

    /// Only errors classified as transient offer Retry; anything the mapper does not recognise defaults to
    /// no retry, so a Retry button never re-runs an action whose failure nobody understood.
    func testUnclassifiedErrorsDefaultToNotRetryable() {
        let custom = UserFacingErrorMapper.map(OpaqueFailure())
        XCTAssertEqual(custom.message, "the widget could not be frobbed")
        XCTAssertFalse(custom.canRetry, "CustomStringConvertible fallback")

        let localized = UserFacingErrorMapper.map(NSError(domain: "com.example.custom", code: 7,
                                                          userInfo: [NSLocalizedDescriptionKey: "Plain words about it"]))
        XCTAssertFalse(localized.canRetry, "NSError with a localized description")

        let bare = UserFacingErrorMapper.map(NSError(domain: "com.example.custom", code: 8))
        XCTAssertFalse(bare.canRetry, "bare NSError fallback")

        XCTAssertFalse(UserFacingErrorMapper.map(NSError(domain: NSPOSIXErrorDomain, code: Int(EINVAL))).canRetry, "POSIX default")
        XCTAssertFalse(UserFacingErrorMapper.map(CocoaError(.fileWriteUnknown)).canRetry, "Cocoa default")
        XCTAssertFalse(UserFacingErrorMapper.map(BankError("the bank could not be frobbed")).canRetry, "BankError with no known code or text")

        // Classified transient errors keep Retry.
        XCTAssertTrue(UserFacingErrorMapper.map(NSError(domain: NSPOSIXErrorDomain, code: Int(EBUSY))).canRetry)
        XCTAssertTrue(UserFacingErrorMapper.map(NSError(domain: NSPOSIXErrorDomain, code: Int(ETIMEDOUT))).canRetry)
        XCTAssertTrue(UserFacingErrorMapper.map(NSError(domain: NSURLErrorDomain, code: NSURLErrorTimedOut)).canRetry)
        XCTAssertTrue(UserFacingErrorMapper.map(BankError("x", code: "busy")).canRetry)
        XCTAssertTrue(UserFacingErrorMapper.map(BankError("fake vani: no reply for jobs mark")).canRetry)
    }

    /// A failure that already cost money never offers Retry, whatever its code.
    func testPaidResumeFailuresAreNeverRetryable() {
        let paid = ResumeCost(usd: 0.01, complete: true, turns: 1)
        for code in ["cancelled", "provider", "timeout", "busy", "store", "keychain", "render", "bind",
                     "too_large", "no_reply", "unreadable_reply", "made_up_code", ""] {
            XCTAssertFalse(UserFacingErrorMapper.map(ResumeFailure(code: code, message: "m", cost: paid)).canRetry, code)
        }
    }
}
