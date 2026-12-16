import Foundation
import XCTest
@testable import VaniApplyKit

final class BankIdentifyingWordsTests: XCTestCase {
    private func makeAnswer(
        key: String,
        labels: [String] = [],
        kind: FieldKind = .text,
        value: [String],
        sensitivity: Sensitivity = .standard
    ) -> Answer {
        Answer(
            key: key,
            labels: labels,
            kind: kind,
            value: value,
            sensitivity: sensitivity,
            signatures: [],
            uses: 1,
            fills: 1,
            updatedAt: "2026-10-01T00:00:00Z",
            review: false
        )
    }

    func testDerivesOnlyIdentifyingWordsAndExcludesNonIdentifyingAnswers() {
        let bank = Bank(answers: [
            "preferred name": makeAnswer(key: "preferred name", labels: ["Preferred name"], kind: .text, value: ["Zephyrine Quicksilver"]),
            "email": makeAnswer(key: "email", labels: ["Email"], kind: .email, value: ["zephyr@personal.example"]),
            "phone": makeAnswer(key: "phone", labels: ["Phone number"], kind: .tel, value: ["+1 (555) 867-5309"]),
            "years experience": makeAnswer(key: "years experience", labels: ["Years of experience"], kind: .text, value: ["Twelve years building distributed systems"]),
            "company name": makeAnswer(key: "company name", labels: ["Current company name"], kind: .text, value: ["Acme Robotics"]),
            "work auth": makeAnswer(key: "work auth", labels: ["Are you authorized to work?"], kind: .select, value: ["Yes"]),
        ])

        let artifact = BankIdentifyingWords.derive(from: bank)
        XCTAssertEqual(artifact.v, BankIdentifyingWords.version)
        XCTAssertFalse(artifact.overflow)
        XCTAssertTrue(artifact.words.contains("zephyrine quicksilver"))
        XCTAssertTrue(artifact.words.contains("zephyrine"))
        XCTAssertTrue(artifact.words.contains("quicksilver"))
        XCTAssertTrue(artifact.words.contains("zephyr personal example"))
        XCTAssertTrue(artifact.words.contains("1 555 867 5309"))
        // Non-identifying answers and other-party names must never appear.
        XCTAssertFalse(artifact.words.contains(where: { $0.contains("distributed") }))
        XCTAssertFalse(artifact.words.contains(where: { $0.contains("acme") }))
        XCTAssertFalse(artifact.words.contains("yes"))
    }

    func testContactShapedTextAnswerIsIncludedAndSecretIsExcluded() {
        let bank = Bank(answers: [
            "notes": makeAnswer(key: "notes", labels: ["Additional notes"], kind: .text, value: ["Reach me at owner@home.example"]),
            "secret": makeAnswer(key: "passport", labels: ["Passport"], kind: .text, value: ["P99999999"], sensitivity: .secret),
        ])

        let artifact = BankIdentifyingWords.derive(from: bank)
        XCTAssertFalse(artifact.overflow)
        XCTAssertTrue(artifact.words.contains("reach me at owner home example"))
        XCTAssertFalse(artifact.words.contains(where: { $0.contains("p99999999") }))
    }

    func testOverflowSetsFlagAndClearsWords() {
        let bank = Bank(answers: [
            "email": makeAnswer(key: "email", labels: ["Email"], kind: .email, value: [String(repeating: "a", count: 250)]),
        ])
        let artifact = BankIdentifyingWords.derive(from: bank)
        XCTAssertTrue(artifact.overflow)
        XCTAssertTrue(artifact.words.isEmpty)
    }

    func testBankStoreWritesMode0600ArtifactAndDropsOnClearAndQuarantine() throws {
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        let fm = FileManager.default

        _ = try store.update { bank in
            bank.answers["preferred name"] = makeAnswer(key: "preferred name", labels: ["Preferred name"], value: ["Zephyrine Quicksilver"])
            bank.answers["bio"] = makeAnswer(key: "bio", labels: ["Why this role?"], value: ["I love building Go tools"])
        }

        XCTAssertTrue(fm.fileExists(atPath: store.identifyingWordsURL.path))
        let mode = try (fm.attributesOfItem(atPath: store.identifyingWordsURL.path)[.posixPermissions] as! NSNumber).intValue
        XCTAssertEqual(mode, 0o600)

        let raw = try Data(contentsOf: store.identifyingWordsURL)
        let decoded = try JSONDecoder().decode(BankIdentifyingWords.Artifact.self, from: raw)
        XCTAssertEqual(decoded.v, 1)
        XCTAssertFalse(decoded.overflow)
        XCTAssertTrue(decoded.words.contains("zephyrine"))
        let text = String(decoding: raw, as: UTF8.self)
        XCTAssertFalse(text.contains("building Go tools"))

        // patch updates the artifact
        _ = try store.patch(
            upsert: [makeAnswer(key: "email", labels: ["Email"], kind: .email, value: ["nova@bank.example"])],
            deleteKeys: ["preferred name"]
        )
        let afterPatch = try JSONDecoder().decode(BankIdentifyingWords.Artifact.self, from: Data(contentsOf: store.identifyingWordsURL))
        XCTAssertFalse(afterPatch.words.contains("zephyrine"))
        XCTAssertTrue(afterPatch.words.contains("nova bank example"))

        // clearBank drops the artifact
        _ = try store.clearBank()
        XCTAssertFalse(fm.fileExists(atPath: store.identifyingWordsURL.path))

        // quarantineCorruptBank drops any stale artifact
        _ = try store.update { bank in
            bank.answers["preferred name"] = makeAnswer(key: "preferred name", labels: ["Preferred name"], value: ["Zephyrine Quicksilver"])
        }
        XCTAssertTrue(fm.fileExists(atPath: store.identifyingWordsURL.path))
        try Data("{corrupt".utf8).write(to: dir.appendingPathComponent("bank.json"))
        _ = try store.quarantineCorruptBank()
        XCTAssertFalse(fm.fileExists(atPath: store.identifyingWordsURL.path))
    }
}
