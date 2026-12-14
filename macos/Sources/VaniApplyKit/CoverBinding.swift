import Foundation

// The one place a used cover letter is bound to a job's page keys in the browsers' cover store
// (CoverStore) and logged. Mirrors ResumeBinding so Vani Apply writes cover letters under the
// canonical posting URL keys (`ResumePageKey.postingKey`) that the extension queries via
// `coverInfo`, `coverGet`, and `coverOpen`.

public enum CoverBinding {
    public struct Bound: Equatable, Sendable {
        public var key: String
        public var entry: CoverStore.Entry

        public init(key: String, entry: CoverStore.Entry) {
            self.key = key
            self.entry = entry
        }
    }

    /// A key the store refused after another was bound (full, or an I/O failure).
    public struct KeyFailure: Equatable, Sendable {
        public var key: String
        public var code: String
        public var message: String

        public init(key: String, code: String, message: String) {
            self.key = key
            self.code = code
            self.message = message
        }
    }

    public struct Outcome: Equatable, Sendable {
        /// Keys now bound, in the order given.
        public var bound: [Bound]
        /// Keys that were not, when at least one was. Never silent: the caller says so.
        public var failures: [KeyFailure]

        public init(bound: [Bound], failures: [KeyFailure]) {
            self.bound = bound
            self.failures = failures
        }
    }

    /// The keys a job's cover letter is bound under: `ResumePageKey.postingKey` of `url` and of `applyURL`,
    /// reusing `ResumeBinding.targets` so resume and cover-letter URL normalization stay identical.
    public static func targets(url: String?, applyURL: String?) -> ResumeBinding.Targets {
        var result = ResumeBinding.targets(url: url, applyURL: applyURL)
        result.skipped = result.skipped.map {
            $0.replacingOccurrences(of: "browser resume", with: "browser cover letter")
        }
        return result
    }

    /// Bind `pdf` (optional) and `body` under each of `keys` (already reduced to page keys; a repeated key
    /// is bound once). One `.cover {"chosen":1}` activity entry is written when at least one key was bound,
    /// whatever their number. Never logs cover-letter text, file names, or posting URLs.
    @discardableResult
    public static func bind(
        name: String = "Cover_Letter.pdf",
        pdf: Data?,
        body: String,
        keys: [String],
        letters: CoverStore,
        store: BankStore?,
        source: Source = .app
    ) throws -> Outcome {
        var unique: [String] = []
        for k in keys where !unique.contains(k) { unique.append(k) }
        guard !unique.isEmpty else {
            throw CoverStore.Failure("bad_request", "there is no page key to save the cover letter under")
        }
        var bound: [Bound] = []
        var failures: [KeyFailure] = []
        var first: CoverStore.Failure?
        for key in unique {
            do {
                bound.append(Bound(key: key, entry: try letters.put(key: key, name: name, pdf: pdf, body: body)))
            } catch let f as CoverStore.Failure {
                first = first ?? f
                failures.append(KeyFailure(key: key, code: f.code, message: f.message))
            }
        }
        guard !bound.isEmpty else {
            throw first ?? CoverStore.Failure("io", "the cover letter could not be saved")
        }
        try? store?.log(ActivityEntry(source: source, event: .cover, counts: ["chosen": 1]))
        return Outcome(bound: bound, failures: failures)
    }

    /// Bind a used cover letter under the job's page keys. Refuses when no valid http(s) address exists,
    /// leaving `CoverStore` and activity logs unchanged.
    @discardableResult
    public static func bindUsed(
        name: String = "Cover_Letter.pdf",
        pdf: Data?,
        body: String,
        targets: ResumeBinding.Targets,
        letters: CoverStore,
        store: BankStore?,
        source: Source = .app
    ) throws -> Outcome {
        guard !targets.keys.isEmpty else {
            throw CoverStore.Failure(
                "bad_request",
                targets.skipped.first ?? "this job has no address a browser cover letter can be saved under"
            )
        }
        return try bind(name: name, pdf: pdf, body: body, keys: targets.keys, letters: letters, store: store, source: source)
    }

    /// What was bound, in a sentence, and every address that was not.
    public static func note(
        for outcome: Outcome,
        targets: ResumeBinding.Targets,
        version: Int? = nil,
        hasPDF: Bool = true
    ) -> String {
        var parts: [String] = []
        let n = outcome.bound.count
        let prefix = version.map { "v\($0) saved" } ?? "Saved"
        if targets.sameKey {
            parts.append("\(prefix) for the browsers under this job's address.")
        } else {
            parts.append(
                n == 1
                    ? "\(prefix) for the browsers under 1 address of this job."
                    : "\(prefix) for the browsers under \(n) addresses of this job."
            )
        }
        if !hasPDF {
            parts.append("Text only (no PDF).")
        }
        for f in outcome.failures {
            parts.append("One address was not saved: \(f.message)")
        }
        parts += targets.skipped
        return parts.joined(separator: " ")
    }
}
