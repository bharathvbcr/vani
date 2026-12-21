import AppKit
import Foundation
import Observation
import UniformTypeIdentifiers
import VaniApplyKit

/// Build, Use, Export and Delete for one posting's cover letter, on the Resume card. Build saves a version.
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
    @ObservationIgnored var feedback: FeedbackCoordinator?

    init(client: (() -> CoverLetterClient)?, bankStore: @escaping () -> BankStore? = { nil }, feedback: FeedbackCoordinator? = nil) {
        self.client = client
        self.bankStore = bankStore
        self.feedback = feedback
    }

    private func updateStatus(_ message: String, warning: Bool? = nil) {
        if let warning { statusIsWarning = warning }
        status = message
        feedback?.announceStatus(message)
    }

    func build(_ job: Job) {
        guard !busy, let make = client else { return }
        busy = true
        statusKey = job.key
        updateStatus("Building the letter…", warning: false)
        let key = job.key
        let letter = make()
        Task {
            let result = await BlockingWork.value { letter.build(key) }
            busy = false
            switch result {
            case let .success(saved):
                updateStatus(
                    saved.pdf ? "Saved v\(saved.version)." : "Saved the text of v\(saved.version). The PDF could not be drawn.",
                    warning: !saved.pdf
                )
            case let .failure(_, message):
                updateStatus(BoundedText.sentence(message), warning: true)
            }
        }
    }

    /// The child run, the file reads, the letter store write and the activity log all take locks or
    /// block on IO, so they run together off the main actor; only the status is set here.
    func use(_ job: Job) {
        guard !busy, let make = client else { return }
        busy = true
        statusKey = job.key
        updateStatus("Using the letter…", warning: false)
        let key = job.key
        let targets = CoverBinding.targets(url: job.url, applyURL: job.applyURL)
        let letter = make()
        let store = bankStore()
        Task {
            let result = await BlockingWork.value { Self.useLetter(key: key, targets: targets, letter: letter, store: store) }
            busy = false
            updateStatus(result.message, warning: result.isWarning)
        }
    }

    /// Export the stored cover letter (PDF if available, else plain text) via a save panel.
    func export(_ job: Job) {
        guard !busy else { return }
        guard let store = bankStore() else {
            updateStatus("The cover letter store is unavailable.")
            return
        }
        busy = true
        let key = job.key
        Task {
            let fetched: Result<(entry: CoverStore.Entry, pdf: Data?, body: String)?, Error> = await BlockingWork.value {
                let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
                do { return .success(try letters.get(key: key)) } catch { return .failure(error) }
            }
            busy = false
            switch fetched {
            case let .failure(error):
                updateStatus(BoundedText.sentence(error.localizedDescription))
            case .success(nil):
                updateStatus("No stored cover letter to export for this job.")
            case let .success(letter?):
                let panel = NSSavePanel()
                if let pdf = letter.pdf {
                    panel.allowedContentTypes = [.pdf]
                    panel.nameFieldStringValue = letter.entry.name
                    guard panel.runModal() == .OK, let url = panel.url else { return }
                    do {
                        try pdf.write(to: url, options: .atomic)
                        try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
                        updateStatus("Exported \(url.lastPathComponent).")
                    } catch {
                        updateStatus(BoundedText.sentence(error.localizedDescription))
                    }
                } else {
                    panel.allowedContentTypes = [.plainText]
                    panel.nameFieldStringValue = "Cover_Letter.txt"
                    guard panel.runModal() == .OK, let url = panel.url else { return }
                    do {
                        try Data(letter.body.utf8).write(to: url, options: .atomic)
                        try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
                        updateStatus("Exported \(url.lastPathComponent).")
                    } catch {
                        updateStatus(BoundedText.sentence(error.localizedDescription))
                    }
                }
            }
        }
    }

    /// Delete the stored cover letter for `job` from the App Group cover store.
    func delete(_ job: Job) {
        guard !busy else { return }
        guard let store = bankStore() else {
            updateStatus("The cover letter store is unavailable.")
            return
        }
        busy = true
        updateStatus("Deleting the letter…")
        let key = job.key
        Task {
            let message = await BlockingWork.value { Self.deleteLetter(key: key, store: store) }
            busy = false
            updateStatus(message)
        }
    }

    private nonisolated static func deleteLetter(key: String, store: BankStore) -> String {
        let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
        do {
            let removed = try letters.delete(key: key)
            if removed {
                try? store.log(ActivityEntry(source: .app, event: .delete, counts: ["letters": 1]))
                return "Deleted the stored cover letter for this job."
            }
            return "No stored cover letter to delete for this job."
        } catch {
            return BoundedText.sentence(error.localizedDescription)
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
                let note = CoverBinding.note(for: outcome, targets: targets, version: used.version)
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
