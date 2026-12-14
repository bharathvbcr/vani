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
    private struct UseStatus: Sendable {
        let message: String
        let isWarning: Bool
    }

    var status = ""
    var statusKey: String?
    var statusIsWarning = false
    var busy = false
    var available: Bool { client != nil }

    init(client: (() -> CoverLetterClient)?, bankStore: @escaping () -> BankStore? = { nil }) {
        self.client = client
        self.bankStore = bankStore
    }

    func build(_ job: Job) {
        guard !busy, let make = client else { return }
        busy = true
        statusKey = job.key
        statusIsWarning = false
        status = "Building the letter…"
        let key = job.key
        let letter = make()
        Task {
            let result = await BlockingWork.value { letter.build(key) }
            busy = false
            switch result {
            case let .success(saved):
                statusIsWarning = !saved.pdf
                status = saved.pdf ? "Saved v\(saved.version)." : "Saved the text of v\(saved.version). The PDF could not be drawn."
            case let .failure(_, message):
                statusIsWarning = true
                status = BoundedText.sentence(message)
            }
        }
    }

    /// The child run, the file reads, the letter store write and the activity log all take locks or
    /// block on IO, so they run together off the main actor; only the status is set here.
    func use(_ job: Job) {
        guard !busy, let make = client else { return }
        busy = true
        statusKey = job.key
        statusIsWarning = false
        status = "Using the letter…"
        let key = job.key
        let targets = CoverBinding.targets(url: job.url, applyURL: job.applyURL)
        let letter = make()
        let store = bankStore()
        Task {
            let result = await BlockingWork.value { Self.useLetter(key: key, targets: targets, letter: letter, store: store) }
            busy = false
            status = result.message
            statusIsWarning = result.isWarning
        }
    }

    /// Runs off the main actor. Returns the status line and whether it warns about a refusal, skip, or partial failure.
    private nonisolated static func useLetter(
        key: String,
        targets: ResumeBinding.Targets,
        letter: CoverLetterClient,
        store: BankStore?
    ) -> UseStatus {
        guard !targets.keys.isEmpty else {
            let why = targets.skipped.first ?? "This job has no http(s) address a browser cover letter can be saved under."
            return UseStatus(message: BoundedText.sentence(why), isWarning: true)
        }
        switch letter.use(key) {
        case let .failure(_, message):
            return UseStatus(message: BoundedText.sentence(message), isWarning: true)
        case let .success(used):
            let text = letter.readAllowed(used.textPath, max: CoverStore.maxTextBytes)
            let pdf = used.pdfPath.flatMap { letter.readAllowed($0, max: CoverStore.maxBytes) }
            guard let store else {
                return UseStatus(message: "The letter was marked used, but this app cannot hand it to the browser.", isWarning: true)
            }
            guard let text, let body = String(data: text, encoding: .utf8), !body.isEmpty else {
                return UseStatus(message: "The used letter could not be read.", isWarning: true)
            }
            let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
            do {
                let outcome = try CoverBinding.bindUsed(
                    name: "Cover_Letter.pdf",
                    pdf: pdf,
                    body: body,
                    targets: targets,
                    letters: letters,
                    store: store
                )
                let note = CoverBinding.note(for: outcome, targets: targets, version: used.version, hasPDF: pdf != nil)
                let warning = !outcome.failures.isEmpty || !targets.skipped.isEmpty
                return UseStatus(message: note, isWarning: warning)
            } catch let f as CoverStore.Failure {
                return UseStatus(message: BoundedText.sentence(f.message), isWarning: true)
            } catch {
                return UseStatus(message: BoundedText.sentence(error.localizedDescription), isWarning: true)
            }
        }
    }
}
