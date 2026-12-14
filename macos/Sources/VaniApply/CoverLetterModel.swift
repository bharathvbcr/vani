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
    var status = ""
    var busy = false
    var available: Bool { client != nil }

    init(client: (() -> CoverLetterClient)?, bankStore: @escaping () -> BankStore? = { nil }) {
        self.client = client
        self.bankStore = bankStore
    }

    func build(_ job: Job) {
        guard !busy, let make = client else { return }
        busy = true
        status = "Building the letter…"
        let key = job.key
        let letter = make()
        Task {
            let result = await BlockingWork.value { letter.build(key) }
            busy = false
            switch result {
            case let .success(saved):
                status = saved.pdf ? "Saved v\(saved.version)." : "Saved the text of v\(saved.version). The PDF could not be drawn."
            case let .failure(_, message):
                status = BoundedText.sentence(message)
            }
        }
    }

    /// The child run, the file reads, the letter store write and the activity log all take locks or
    /// block on IO, so they run together off the main actor; only the status is set here.
    func use(_ job: Job) {
        guard !busy, let make = client else { return }
        busy = true
        status = "Using the letter…"
        let key = job.key
        let letter = make()
        let store = bankStore()
        Task {
            let message = await BlockingWork.value { Self.useLetter(key: key, letter: letter, store: store) }
            busy = false
            status = message
        }
    }

    /// Export the stored cover letter (PDF if available, else plain text) via a save panel.
    func export(_ job: Job) {
        guard !busy else { return }
        guard let store = bankStore() else {
            status = "The cover letter store is unavailable."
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
                status = BoundedText.sentence(error.localizedDescription)
            case .success(nil):
                status = "No stored cover letter to export for this job."
            case let .success(letter?):
                let panel = NSSavePanel()
                if let pdf = letter.pdf {
                    panel.allowedContentTypes = [.pdf]
                    panel.nameFieldStringValue = letter.entry.name
                    guard panel.runModal() == .OK, let url = panel.url else { return }
                    do {
                        try pdf.write(to: url, options: .atomic)
                        try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
                        status = "Exported \(url.lastPathComponent)."
                    } catch {
                        status = BoundedText.sentence(error.localizedDescription)
                    }
                } else {
                    panel.allowedContentTypes = [.plainText]
                    panel.nameFieldStringValue = "Cover_Letter.txt"
                    guard panel.runModal() == .OK, let url = panel.url else { return }
                    do {
                        try Data(letter.body.utf8).write(to: url, options: .atomic)
                        try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
                        status = "Exported \(url.lastPathComponent)."
                    } catch {
                        status = BoundedText.sentence(error.localizedDescription)
                    }
                }
            }
        }
    }

    /// Delete the stored cover letter for `job` from the App Group cover store.
    func delete(_ job: Job) {
        guard !busy else { return }
        guard let store = bankStore() else {
            status = "The cover letter store is unavailable."
            return
        }
        busy = true
        status = "Deleting the letter…"
        let key = job.key
        Task {
            let message = await BlockingWork.value { Self.deleteLetter(key: key, store: store) }
            busy = false
            status = message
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

    /// Runs off the main actor. Returns the status line.
    private nonisolated static func useLetter(key: String, letter: CoverLetterClient, store: BankStore?) -> String {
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
            let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
            do {
                _ = try letters.put(key: key, name: "Cover_Letter.pdf", pdf: pdf, body: body)
                try? store.log(ActivityEntry(source: .app, event: .cover, counts: ["chosen": 1]))
                return "v\(used.version) is the letter the browser may attach."
            } catch {
                return BoundedText.sentence(error.localizedDescription)
            }
        }
    }
}
