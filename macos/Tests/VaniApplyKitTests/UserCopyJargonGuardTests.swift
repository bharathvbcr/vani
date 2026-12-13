import Foundation
import XCTest
@testable import VaniApplyKit

final class UserCopyJargonGuardTests: XCTestCase {
    private static let bannedPatterns: [(label: String, pattern: String)] = [
        ("Jarvis", #"\bJarvis\b"#),
        ("rkb", #"\brkb\b"#),
        ("Lappi", #"\bLappi\b"#),
        ("DevPrism", #"\bDevPrism\b"#),
        ("decide.daily_usd", #"decide\.daily_usd"#),
        ("anthropic-account", #"anthropic-account"#),
        ("bank executable is missing", #"bank executable is missing"#),
        ("vani run-once", #"vani run-once"#),
        ("VANI_STATE_DIR", #"VANI_STATE_DIR"#),
        ("stale Settings ▸ Claude drafting", #"Settings\s*▸\s*Claude drafting"#),
    ]

    private func assertNoBannedJargon(_ text: String, context: String, file: StaticString = #filePath, line: UInt = #line) {
        for (label, pattern) in Self.bannedPatterns {
            let regex = try! NSRegularExpression(pattern: pattern, options: [.caseInsensitive])
            let range = NSRange(text.startIndex..<text.endIndex, in: text)
            if regex.firstMatch(in: text, options: [], range: range) != nil {
                XCTFail("Banned jargon '\(label)' found in \(context): \(text)", file: file, line: line)
            }
        }
    }

    func testAllCatalogStringsContainNoBannedJargon() {
        XCTAssertFalse(UserCopy.allCatalogStrings.isEmpty)
        for (idx, text) in UserCopy.allCatalogStrings.enumerated() {
            assertNoBannedJargon(text, context: "UserCopy.allCatalogStrings[\(idx)]")
        }
    }

    func testTranslateErrorDetailReplacesEveryBannedTerm() {
        let raw = "Jarvis failed: bank executable is missing; rkb and DevPrism and Lappi; decide.daily_usd.llm; anthropic-account doctor; vani run-once; VANI_STATE_DIR"
        let translated = UserCopy.translateErrorDetail(raw)
        assertNoBannedJargon(translated, context: "UserCopy.translateErrorDetail")
        XCTAssertTrue(translated.contains("contact storage"), translated)
        XCTAssertTrue(translated.contains("local contact storage is unavailable"), translated)
        XCTAssertTrue(translated.contains("resume builder"), translated)
        XCTAssertTrue(translated.contains("skills analysis"), translated)
        XCTAssertTrue(translated.contains("secondary classifier"), translated)
        XCTAssertTrue(translated.contains("daily spending cap"), translated)
        XCTAssertTrue(translated.contains("your Anthropic account settings"), translated)
        XCTAssertTrue(translated.contains("manual job fetch"), translated)
        XCTAssertTrue(translated.contains("state folder"), translated)
    }

    func testDraftErrorsUsePlainLanguageAndCurrentSettingsSection() {
        let cases: [(String?, String?, String?)] = [
            ("budget_exhausted", "decide.daily_usd.llm exceeded", nil),
            ("account", "anthropic-account is not installed", nil),
            ("config", "missing llm.provider", nil),
            ("timeout", "timed out", nil),
            ("ungrounded", "raw", "The draft named something unbacked."),
            ("other", "Jarvis bank executable is missing", nil),
        ]
        for (code, error, ungrounded) in cases {
            let translated = UserCopy.draftError(code: code, error: error, ungroundedText: ungrounded)
            assertNoBannedJargon(translated.message, context: "UserCopy.draftError(\(code ?? "nil"))")
        }
        let cfg = UserCopy.draftError(code: "config", error: "no model", ungroundedText: nil)
        XCTAssertTrue(cfg.message.contains("Settings ▸ Vani (Jobs and Claude drafting)"), cfg.message)
        XCTAssertNotNil(cfg.technicalDetails)
    }

    func testRetriageAndBatchErrorsContainNoBannedJargon() {
        let codes = [
            "bad_request", "unknown_key", "text_gone", "untriaged", "no_llm", "no_key",
            "cap_reached", "provider", "timeout", "refused", "unsure", "unreadable",
            "busy", "store", "store_full", "config", "account", "keychain", "settings",
            "too_large", "no_reply", "unreadable_reply", "unknown",
        ]
        let raw = "anthropic-account failed; decide.daily_usd.llm; Jarvis; DevPrism; Lappi; rkb"
        for code in codes {
            if let text = RetriagePresentation.errorText(for: RetriageFailure(code: code, message: raw)) {
                assertNoBannedJargon(text.message, context: "RetriagePresentation.errorText(\(code))")
            }
            if let stop = RetriageBatchPresentation.stopWords(code, message: raw) {
                assertNoBannedJargon(stop, context: "RetriageBatchPresentation.stopWords(\(code))")
            }
        }
    }

    func testResumeWordsChecksAndFailuresContainNoBannedJargon() {
        for state in ["passed", "soft", "failed", "not_run", "could_not_run", "unknown", nil] {
            let fit = ResumeWords.fit(state)
            assertNoBannedJargon(fit.short + " " + fit.long, context: "ResumeWords.fit(\(state ?? "nil"))")
            let lint = ResumeWords.lint(state)
            assertNoBannedJargon(lint.short + " " + lint.long, context: "ResumeWords.lint(\(state ?? "nil"))")
        }
        let raw = "rkb lint error; anthropic-account doctor; decide.daily_usd.llm; DevPrism"
        for code in ResumeWords.knownCodes {
            if let failure = ResumeWords.failure(ResumeFailure(code: code, message: raw)) {
                assertNoBannedJargon(failure.message, context: "ResumeWords.failure(\(code))")
            }
        }
        let stale = ResumeEligibility(state: "stale", unverified: ["b1"], why: "rkb no longer double-verifies a figure in b1")
        if let detail = ResumeWords.eligibilityDetail(stale) {
            assertNoBannedJargon(detail, context: "ResumeWords.eligibilityDetail")
        }
        let capDry = ResumeDryRun(
            key: "k", model: "claude-opus-5-5", opusUsable: true, current: 0,
            budget: ResumeBudget(dailyCapUSD: 20, spentUSD: 20, remainingUSD: 0),
            estimate: ResumeEstimate(turns: 1, inputTokens: 1000, maxOutputTokens: 1000, maxUSD: 0.1, capReached: true)
        )
        if let blocked = ResumeWords.confirmation(for: capDry).blockedReason {
            assertNoBannedJargon(blocked, context: "ResumeWords.confirmation.blockedReason")
        }
    }

    func testJobsGapsAndHomeOverviewContainNoBannedJargon() {
        let gap = JobsGaps.Gap(term: "Rust", roles: 3, missing: 2, weight: 10, missingWeight: 6, companies: 2)
        assertNoBannedJargon(gap.basisLabel, context: "JobsGaps.Gap.basisLabel")
        assertNoBannedJargon(gap.weightHelp, context: "JobsGaps.Gap.weightHelp")

        let unjudged = JobsGaps(roles: 2, withMissing: 0, targetKnown: false)
        assertNoBannedJargon(unjudged.statusText ?? "", context: "JobsGaps.unjudged.statusText")
        assertNoBannedJargon(unjudged.targetNote ?? "", context: "JobsGaps.unjudged.targetNote")
        assertNoBannedJargon(unjudged.summaryLine, context: "JobsGaps.unjudged.summaryLine")

        let none = JobsGaps(roles: 2, withMissing: 1, targetKnown: false)
        assertNoBannedJargon(none.statusText ?? "", context: "JobsGaps.none.statusText")

        let items = HomeOverview.setupItems(.init(
            storeError: nil,
            answerCount: 1,
            pipeline: .failed("vani run-once failed with VANI_STATE_DIR error"),
            browsers: .connected,
            agentEnabled: true
        ))
        for item in items {
            assertNoBannedJargon(item.title + " " + item.detail, context: "HomeOverview.setupItems(\(item.id))")
        }
    }
}
