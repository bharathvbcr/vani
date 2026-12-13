import Foundation
import XCTest
@testable import VaniApplyKit

/// Pins VaniApplyKit's PersonalContainment matcher directly to extension/test/vectors/personal-containment.json
/// so Swift, TypeScript, and Go never drift on identifying-word matching.
final class PersonalContainmentTests: XCTestCase {
    private func vectors() throws -> [String: Any] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("extension/test/vectors/personal-containment.json")
        return try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
    }

    private func decodeAnswers(_ raw: Any?) throws -> [Answer] {
        let list = try XCTUnwrap(raw as? [[String: Any]])
        return try list.map { obj in
            let key = try XCTUnwrap(obj["key"] as? String)
            let labels = obj["labels"] as? [String] ?? []
            let kindRaw = obj["kind"] as? String ?? "text"
            let kind = FieldKind(rawValue: kindRaw) ?? .text
            let value = obj["value"] as? [String] ?? []
            return Answer(key: key, labels: labels, kind: kind, value: value, sensitivity: .standard,
                          signatures: [], uses: 0, fills: 0, updatedAt: "", review: false)
        }
    }

    func testOwnNameVectors() throws {
        let ownNames = try XCTUnwrap(try vectors()["own_names"] as? [[String: Any]])
        XCTAssertGreaterThan(ownNames.count, 50)
        for item in ownNames {
            let text = try XCTUnwrap(item["text"] as? String)
            let want = try XCTUnwrap(item["own"] as? Bool)
            XCTAssertEqual(PersonalContainment.ownNameWording(text), want, "ownNameWording(\(text))")
        }
    }

    func testContactWordingVectors() throws {
        let cases = try XCTUnwrap(try vectors()["contact_wordings"] as? [[String: Any]])
        XCTAssertGreaterThan(cases.count, 50)
        for item in cases {
            let text = try XCTUnwrap(item["text"] as? String)
            let want = try XCTUnwrap(item["searched"] as? Bool)
            XCTAssertEqual(PersonalContainment.identifyingWording(text), want, "identifyingWording(\(text))")
        }
    }

    func testResidenceWordingVectors() throws {
        let cases = try XCTUnwrap(try vectors()["residence_wordings"] as? [[String: Any]])
        XCTAssertGreaterThanOrEqual(cases.count, 10)
        for item in cases {
            let text = try XCTUnwrap(item["text"] as? String)
            let want = try XCTUnwrap(item["residence"] as? Bool)
            XCTAssertEqual(PersonalContainment.residenceWording(text), want, "residenceWording(\(text))")
        }
    }

    func testBankTextsAnswersAndPostingsVectors() throws {
        let v = try vectors()
        let bankAnswers = try decodeAnswers(v["bank"])
        let idents = PersonalContainment.identifyingWords(answers: bankAnswers)

        let texts = try XCTUnwrap(v["texts"] as? [[String: Any]])
        XCTAssertGreaterThan(texts.count, 15)
        for item in texts {
            let text = try XCTUnwrap(item["text"] as? String)
            let want = try XCTUnwrap(item["holds"] as? Bool)
            XCTAssertEqual(PersonalContainment.holdsIdentifying(text, idents: idents), want, "holdsIdentifying(\(text))")
        }

        let answers = try XCTUnwrap(v["answers"] as? [[String: Any]])
        for item in answers {
            let key = try XCTUnwrap(item["key"] as? String)
            let labels = try XCTUnwrap(item["labels"] as? [String])
            let keySent = try XCTUnwrap(item["key_sent"] as? Bool)
            let labelsSent = try XCTUnwrap(item["labels_sent"] as? [String])
            XCTAssertEqual(!PersonalContainment.leaksNamed(key, idents: idents), keySent, "key_sent(\(key))")
            if keySent {
                let kept = labels.filter { !PersonalContainment.leaksNamed($0, idents: idents) }
                XCTAssertEqual(kept, labelsSent, "labels_sent(\(key))")
            }
        }

        let postings = try XCTUnwrap(v["postings"] as? [[String: Any]])
        for item in postings {
            let job = try XCTUnwrap(item["job"] as? [String: String])
            let sent = try XCTUnwrap(item["sent"] as? [String: String])
            let company = try XCTUnwrap(job["company"])
            let title = try XCTUnwrap(job["title"])
            let desc = try XCTUnwrap(job["description"])
            XCTAssertEqual(PersonalContainment.leaks(company, idents: idents) ? "" : company, sent["company"])
            XCTAssertEqual(PersonalContainment.leaks(title, idents: idents) ? "" : title, sent["title"])
            XCTAssertEqual(PersonalContainment.scrubPostingLines(desc, idents: idents), sent["description"])
        }
    }

    func testScenarioVectors() throws {
        let scenarios = try XCTUnwrap(try vectors()["scenarios"] as? [[String: Any]])
        XCTAssertGreaterThan(scenarios.count, 20)
        for (idx, sc) in scenarios.enumerated() {
            let answers = try decodeAnswers(sc["bank"])
            let idents = PersonalContainment.identifyingWords(answers: answers)
            if let questions = sc["questions"] as? [[String: Any]] {
                for q in questions {
                    let text = try XCTUnwrap(q["text"] as? String)
                    let sent = try XCTUnwrap(q["sent"] as? Bool)
                    XCTAssertEqual(!PersonalContainment.leaksNamed(text, idents: idents), sent, "scenario \(idx) question \(text)")
                }
            }
            if let lines = sc["description_lines"] as? [[String: Any]] {
                for line in lines {
                    let text = try XCTUnwrap(line["text"] as? String)
                    let kept = try XCTUnwrap(line["kept"] as? Bool)
                    XCTAssertEqual(!PersonalContainment.leaks(text, idents: idents), kept, "scenario \(idx) line \(text)")
                }
            }
        }
    }

    func testOverflowFailsClosed() {
        let unbreakable = Answer(key: "full name", labels: ["Full name"], kind: .text,
                                 value: [String(repeating: "x", count: PersonalContainment.maxIdentChars + 1)],
                                 sensitivity: .standard, signatures: [], uses: 0, fills: 0, updatedAt: "", review: false)
        let idents = PersonalContainment.identifyingWords(answers: [unbreakable])
        XCTAssertEqual(idents, [PersonalContainment.identOverflow])
        XCTAssertTrue(PersonalContainment.holdsIdentifying("Ordinary question", idents: idents))
        XCTAssertFalse(PersonalContainment.holdsIdentifying("   ", idents: idents))

        let tooMany = (0..<(PersonalContainment.maxIdent + 5)).map { i in
            Answer(key: "email \(i)", labels: ["Email"], kind: .email, value: ["user\(i)@example.invalid"],
                   sensitivity: .standard, signatures: [], uses: 0, fills: 0, updatedAt: "", review: false)
        }
        XCTAssertEqual(PersonalContainment.identifyingWords(answers: tooMany), [PersonalContainment.identOverflow])
    }

    func testPersonalShapeAndAutocompleteKey() {
        XCTAssertTrue(PersonalContainment.personalShape("reach ada@example.invalid"))
        XCTAssertTrue(PersonalContainment.personalShape("visit https://example.invalid/u"))
        XCTAssertTrue(PersonalContainment.personalShape("call 555 010 7777"))
        XCTAssertFalse(PersonalContainment.personalShape("How did you hear about us?"))
        XCTAssertEqual(PersonalContainment.autocompleteKey("section-a shipping given-name"), "first name")
        XCTAssertEqual(PersonalContainment.autocompleteKey("address-level2"), "city")
        XCTAssertEqual(PersonalContainment.autocompleteKey("off"), "")
    }
}
