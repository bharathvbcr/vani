import Foundation

/// A translated user-facing error with plain-language guidance and optional raw diagnostics
/// shown only inside a collapsible "Technical details" disclosure.
public struct TranslatedError: Equatable, Sendable {
    public var message: String
    public var technicalDetails: String?

    public init(message: String, technicalDetails: String? = nil) {
        self.message = message
        self.technicalDetails = technicalDetails
    }
}

/// Centralized plain-language product copy and error translation for Vani Apply.
///
/// All user-visible strings here avoid internal codenames (`Jarvis`, `rkb`, `Lappi`, `DevPrism`),
/// raw config keys (`decide.daily_usd.llm`, `llm.provider`), environment variables (`VANI_STATE_DIR`),
/// and terminal commands (`vani run-once`, `anthropic-account doctor`).
public enum UserCopy {
    // MARK: - Navigation & product vocabulary

    public static let settingsVaniSection = "Settings ▸ Vani (Jobs and Claude drafting)"
    public static let settingsModelsSection = "Settings ▸ Models"
    public static let pipelineTab = "Pipeline"

    // MARK: - Error translation

    private static let replacements: [(pattern: String, replacement: String)] = [
        ("bank executable is missing", "local contact storage is unavailable"),
        ("anthropic-account doctor", "your Anthropic account settings"),
        ("anthropic-account", "Anthropic account"),
        ("decide\\.daily_usd\\.llm", "daily spending cap"),
        ("decide\\.daily_usd", "daily spending cap"),
        ("vani run-once", "manual job fetch"),
        ("VANI_STATE_DIR", "state folder"),
        ("llm\\.provider", "language model provider"),
        ("llm\\.model", "language model"),
        ("\\bJarvis\\b", "contact storage"),
        ("\\bDevPrism\\b", "skills analysis"),
        ("\\bLappi\\b", "secondary classifier"),
        ("\\brkb\\b", "resume builder"),
    ]

    /// Replaces internal codenames, config keys, and CLI commands in raw diagnostic text
    /// with plain product language. Never adds or fabricates personal data.
    public static func translateErrorDetail(_ raw: String) -> String {
        var out = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !out.isEmpty else { return "" }
        for (pattern, replacement) in replacements {
            if let regex = try? NSRegularExpression(pattern: pattern, options: [.caseInsensitive]) {
                let range = NSRange(out.startIndex..<out.endIndex, in: out)
                out = regex.stringByReplacingMatches(in: out, options: [], range: range, withTemplate: replacement)
            }
        }
        return out
    }

    // MARK: - Shared error copy

    public static let dailySpendingCapSpent = "Today's daily spending cap is reached. Try again tomorrow."
    public static let dailySpendingCapBlockedSonnet = "Today's daily spending cap is already spent, so Sonnet cannot be asked until it resets."
    public static let dailySpendingCapBatchStopped = "today's daily spending cap was reached."
    public static let noLanguageModelConfigured = "No language-model provider is configured. Choose one in \(settingsModelsSection), then try again."
    public static let anthropicAccountUnavailable = "Your Anthropic account could not be loaded on this Mac. Check \(settingsVaniSection)."

    public static func dailySpendingCapFirstTurn(model: String) -> String {
        "What is left of today's daily spending cap is less than the first turn can cost, so \(model) cannot be asked until it resets."
    }

    public static func anthropicAccountError(detail: String) -> String {
        let translated = translateErrorDetail(detail)
        if translated.isEmpty {
            return "Vani could not start with your Anthropic account. Check \(settingsVaniSection)."
        }
        return "Vani could not start with your Anthropic account: \(translated). Check \(settingsVaniSection)."
    }

    public static func draftError(code: String?, error: String?, ungroundedText: String?) -> TranslatedError {
        let rawError = error?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let translated = translateErrorDetail(rawError)
        let details = diagnosticDetails(code: code, rawError: rawError)
        switch code {
        case "budget_exhausted", "cap_reached", "budget":
            return TranslatedError(message: dailySpendingCapSpent, technicalDetails: details)
        case "account":
            return TranslatedError(message: anthropicAccountError(detail: rawError), technicalDetails: details)
        case "config":
            let msg = translated.isEmpty
                ? "Vani is not set up for drafting. Check \(settingsVaniSection)."
                : "Vani is not set up for drafting: \(translated). Check \(settingsVaniSection)."
            return TranslatedError(message: msg, technicalDetails: details)
        case "timeout":
            return TranslatedError(message: "Claude did not answer in time. Try again.", technicalDetails: details)
        case "ungrounded":
            let msg = ungroundedText.map(translateErrorDetail) ?? "Drafting failed."
            return TranslatedError(message: msg, technicalDetails: details)
        default:
            let msg = translated.isEmpty ? "Drafting failed." : translated
            return TranslatedError(message: msg, technicalDetails: details)
        }
    }

    public static func vaniUnavailableDetail(_ raw: String) -> String {
        let translated = translateErrorDetail(PipelineStatus.bounded(raw, max: 120))
        return translated.isEmpty ? "Vani could not be reached" : "Vani could not be reached: \(translated)"
    }

    public static func manualRunExited(code: Int32) -> String {
        "The manual run stopped unexpectedly (exit code \(code)). Open Logs in the \(pipelineTab) tab for details."
    }

    private static func diagnosticDetails(code: String?, rawError: String) -> String? {
        var parts: [String] = []
        if let code, !code.isEmpty { parts.append("Code: \(code)") }
        if !rawError.isEmpty { parts.append("Detail: \(rawError)") }
        return parts.isEmpty ? nil : parts.joined(separator: "\n")
    }

    // MARK: - Settings & views copy

    public static let settingsVaniSummary =
        "Jobs lists the roles in your state folder and keeps your saved, applied and hidden marks and notes beside it; it spends nothing. Drafts use the language model and daily spending cap from your Vani config, shared with the daily listings run. Leave paths empty to use Vani's default folder. When Claude is selected, Vani uses the Anthropic account chosen above from your login Keychain; this app never sees the key."

    public static let settingsVaniTechnicalDetails =
        "Default folder: ~/Library/Application Support/Vani (marks stored in marks/). Drafting uses the language model and daily spending cap from your Vani config. Anthropic accounts are read from ~/.anthropic-accounts and your login Keychain."

    public static let settingsMotivationSummary =
        "Your own words on what you care about in your work and why. Drafts use them only for questions like \u{201C}Why <company>?\u{201D}, tying your reasons to what the posting says; the model is told not to add reasons you did not give. This text is sent to the model: do not put your name, contact details, location, work authorization, or names of people, employers or schools in it. Saved in the Vani config above, which Vani checks before it writes."

    public static let settingsExclusionsSummary =
        "Type an entry and press Return; paste several lines to add each. Any case. Each change is saved at once, and Jobs hides the roles it matches; the next run drops them, and removing an entry brings its roles back. Roles you saved, applied to or hid are never dropped. The line under each list says how it matches. Saved in the Vani config above."

    public static let modelSettingsSummary =
        "The decision model answers each posting's triage questions; the language model writes drafts and re-reads the postings the decision model was unsure about. Saved in the Vani config above, with each model's prices and the provider's host, in one write Vani checks first. Spend stays within your daily spending caps for the decision model and language model. Readings are filed under each model's own name."

    public static let modelSettingsKeySummary =
        "A pasted key is saved in your login Keychain for this Mac user and is handed only to Vani when this app starts it. Claude's key stays with your Anthropic account (the account picker above)."

    public static let browsersChromeSteps =
        "1. In Chrome Extensions, turn on Developer mode, choose Load unpacked, and pick the extension folder. 2. Check that the ID Chrome shows matches the one above. 3. Click Connect. Until connected, the extension keeps answers inside Chrome."

    public static func browsersChromeTechnicalDetails(hostName: String) -> String {
        "Connecting writes \(hostName).json in Chrome's NativeMessagingHosts folder; Disconnect removes it."
    }

    // MARK: - Jobs & Pipeline copy

    public static let savedSearchesEmpty =
        "Nothing saved yet. Save a listing page from the browser extension to track it here."

    public static let noPostingsEmptyGuidance =
        "If Vani uses another state folder, choose it under \(settingsVaniSection), or start a run from the \(pipelineTab) tab to retrieve roles here."

    public static let allJobsEmpty =
        "Start a run from the \(pipelineTab) tab to retrieve roles."

    public static let pipelineManualTrigger = "You (manual run)"
    public static let pipelineSecondaryClassifierLabel = "Secondary classifier"

    // MARK: - Resume Studio & Skills analysis copy

    public static let resumeOrphanHelp =
        "The resume builder's fit report names this bullet: its last line is a single word. The wording is reviewed text, so it cannot be reworded here; swap it, or move it, to change the break."

    public static let resumeUnfittedBanner =
        "This is how the resume builder draws the page on screen. The page count and the line breaks are not measured until you Fit."

    public static let resumeFlaggedMissingTitle = "Flagged missing by skills analysis"

    public static let skillsToBuildHelp =
        "Skills the roles in this list ask for that you lack. Skills-analysis gaps come first, then skills your target summary does not name. Click a skill to see example roles; click a role to open it. This does not change the list."

    public static let jobsRelevanceRankBasis = "from skills analysis rank and target keywords"
    public static let jobsKeywordGapChip = "Skills analysis: missing or weak"
    public static let jobsKeywordGapHelp = "skills analysis found it missing or weak in your knowledge base"

    public static func insightsRankBasis(_ count: Int) -> String {
        "\(count) by skills analysis rank"
    }

    public static let scoreFactorCoverageExplanation =
        "how much of the posting's must-haves your résumé covers (skills analysis)"

    public static let scoreFactorKBMatchExplanation =
        "a language model's read of whether the posting's work is the work in your knowledge base (asked only for the top postings)"

    public static func resumeEditForbiddenChar(field: String, char: String) -> String {
        "\(field) may not contain \(char): the resume builder would render it."
    }

    public static func resumeEditQuantifiedWarning(quant: Int, total: Int, pct: Int) -> String {
        "Only \(quant) of \(total) bullets carry a figure (\(pct)%); the resume builder's lint requires at least 85%."
    }

    public static func resumeEditImpactWarning(impact: Int, quant: Int, pct: Int) -> String {
        "Only \(impact) of \(quant) quantified bullets carry a percentage, multiple, time or rate (\(pct)%); the resume builder's lint requires at least 75%."
    }

    public static func gapsBasisLabel(missing: Int, roles: Int, roleCountText: String) -> String {
        if missing > 0 {
            return missing >= roles
                ? "Found missing by skills analysis in \(roleCountText)"
                : "Found missing by skills analysis in \(missing) of \(roleCountText)"
        }
        return "Not named by your target summary"
    }

    public static func gapsWeightMissingNote(_ formattedWeight: String) -> String {
        " \(formattedWeight) of it from roles where skills analysis found it missing."
    }

    public static let gapsUnjudgedStatus =
        "No gaps could be judged: no role has a skills analysis and your target summary was not read."

    public static let gapsNoneWithoutKeywordsStatus =
        "No skills-analysis gaps found. Keyword gaps were not judged."

    public static let gapsTargetNote =
        "Only skills-analysis gaps were counted: your target summary was not read."

    public static func gapsSummaryLine(roleCountText: String, withMissing: Int) -> String {
        "\(roleCountText), \(withMissing) with a skills analysis"
    }

    // MARK: - Jargon-guard catalog

    /// Every centralized user-visible string (excluding collapsible technical disclosures),
    /// verified by automated jargon-guard tests.
    public static var allCatalogStrings: [String] {
        [
            settingsVaniSection,
            settingsModelsSection,
            pipelineTab,
            dailySpendingCapSpent,
            dailySpendingCapBlockedSonnet,
            dailySpendingCapBatchStopped,
            noLanguageModelConfigured,
            anthropicAccountUnavailable,
            dailySpendingCapFirstTurn(model: ResumeWords.modelName),
            anthropicAccountError(detail: ""),
            anthropicAccountError(detail: "missing key"),
            vaniUnavailableDetail("timeout"),
            manualRunExited(code: 1),
            settingsVaniSummary,
            settingsMotivationSummary,
            settingsExclusionsSummary,
            modelSettingsSummary,
            modelSettingsKeySummary,
            browsersChromeSteps,
            savedSearchesEmpty,
            noPostingsEmptyGuidance,
            allJobsEmpty,
            pipelineManualTrigger,
            pipelineSecondaryClassifierLabel,
            resumeOrphanHelp,
            resumeUnfittedBanner,
            resumeFlaggedMissingTitle,
            skillsToBuildHelp,
            jobsRelevanceRankBasis,
            jobsKeywordGapChip,
            jobsKeywordGapHelp,
            insightsRankBasis(3),
            scoreFactorCoverageExplanation,
            scoreFactorKBMatchExplanation,
            resumeEditForbiddenChar(field: "Title", char: "<"),
            resumeEditQuantifiedWarning(quant: 4, total: 10, pct: 40),
            resumeEditImpactWarning(impact: 2, quant: 4, pct: 50),
            gapsBasisLabel(missing: 2, roles: 3, roleCountText: "3 roles"),
            gapsBasisLabel(missing: 1, roles: 1, roleCountText: "1 role"),
            gapsBasisLabel(missing: 0, roles: 2, roleCountText: "2 roles"),
            gapsWeightMissingNote("4.5"),
            gapsUnjudgedStatus,
            gapsNoneWithoutKeywordsStatus,
            gapsTargetNote,
            gapsSummaryLine(roleCountText: "12 roles", withMissing: 4),
        ]
    }
}
