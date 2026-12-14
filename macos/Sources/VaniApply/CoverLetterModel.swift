import Foundation
import Observation
import VaniApplyKit

/// Build and Use for one posting's cover letter, on the Resume card. Build saves a version.
/// Use is what the extension may fetch. The log records an event and a count, never the text.
@MainActor
@Observable
final class CoverLetterModel {
    private let client: (() -> CoverLetterClient)?
    private let bankStore: () -> BankStore?
    private var statuses: [String: String] = [:]
    private var busyKeys: Set<String> = []
    private var lastKey: String?
    var status: String { lastKey.flatMap { statuses[$0] } ?? "" }
    var busy: Bool { !busyKeys.isEmpty }
    var available: Bool { client != nil }

    init(client: (() -> CoverLetterClient)?, bankStore: @escaping () -> BankStore? = { nil }) {
        self.client = client
        self.bankStore = bankStore
    }

    func status(for jobKey: String) -> String {
        statuses[jobKey] ?? ""
    }

    func isBusy(for jobKey: String) -> Bool {
        busyKeys.contains(jobKey)
    }

    func build(_ job: Job) {
        let key = job.key
        guard !busyKeys.contains(key), let make = client else { return }
        busyKeys.insert(key)
        lastKey = key
        statuses[key] = "Building the letter…"
        let letter = make()
        Task {
            let result = await BlockingWork.value { letter.build(key) }
            busyKeys.remove(key)
            lastKey = key
            switch result {
            case let .success(saved):
                statuses[key] = saved.pdf ? "Saved v\(saved.version)." : "Saved the text of v\(saved.version). The PDF could not be drawn."
            case let .failure(_, message):
                statuses[key] = BoundedText.sentence(message)
            }
        }
    }

    /// The child run, the file reads, the letter store write and the activity log all take locks or
    /// block on IO, so they run together off the main actor; only the status is set here.
    func use(_ job: Job) {
        let key = job.key
        guard !busyKeys.contains(key), let make = client else { return }
        busyKeys.insert(key)
        lastKey = key
        statuses[key] = "Using the letter…"
        let targets = ResumeBinding.targets(url: job.url, applyURL: job.applyURL)
        let letter = make()
        let store = bankStore()
        Task {
            let message = await BlockingWork.value { Self.useLetter(key: key, targets: targets, letter: letter, store: store) }
            busyKeys.remove(key)
            lastKey = key
            statuses[key] = message
        }
    }

    /// Runs off the main actor. Returns the status line.
    private nonisolated static func useLetter(key: String, targets: ResumeBinding.Targets, letter: CoverLetterClient, store: BankStore?) -> String {
        switch letter.use(key) {
        case let .failure(_, message):
            return BoundedText.sentence(message)
        case let .success(used):
            let text = letter.readAllowed(used.textPath, max: CoverStore.maxTextBytes)
            let pdf = used.pdfPath.flatMap { letter.readAllowed($0, max: CoverStore.maxBytes) }
            guard let store else {
                return "The letter was marked used, but this app cannot hand it to the browser."
            }
            guard let text, let body = String(data: text, encoding: .utf8), !body.isEmpty else {
                return "The used letter could not be read."
            }
            guard !targets.keys.isEmpty else {
                return "The letter was marked used, but this job has no web address the browser can match."
            }
            let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
            var bound = 0
            var firstError: Error?
            for targetKey in targets.keys {
                do {
                    _ = try letters.put(key: targetKey, name: "Cover_Letter.pdf", pdf: pdf, body: body)
                    bound += 1
                } catch {
                    firstError = firstError ?? error
                }
            }
            guard bound > 0 else {
                return BoundedText.sentence(firstError?.localizedDescription ?? "The cover letter could not be saved.")
            }
            try? store.log(ActivityEntry(source: .app, event: .cover, counts: ["chosen": 1]))
            return "v\(used.version) is the letter the browser may attach."
        }
    }
}
