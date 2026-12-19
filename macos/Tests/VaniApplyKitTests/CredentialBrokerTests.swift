import Foundation
import XCTest
@testable import VaniApplyKit

final class CredentialBrokerTests: XCTestCase {

    func testCanonicalOriginEnforcesExactSchemeAndHost() {
        XCTAssertEqual(CanonicalOrigin.parse("https://acme.myworkdayjobs.com"), "https://acme.myworkdayjobs.com")
        XCTAssertEqual(CanonicalOrigin.parse("HTTPS://ACME.MYWORKDAYJOBS.COM"), "https://acme.myworkdayjobs.com")
        XCTAssertEqual(CanonicalOrigin.parse("http://localhost:8080"), "http://localhost:8080")
        XCTAssertEqual(CanonicalOrigin.parse("https://boards.greenhouse.io:8443"), "https://boards.greenhouse.io:8443")

        // Reject paths, trailing slashes, queries, fragments, userinfo, non-http(s), default port suffixes, whitespace.
        XCTAssertNil(CanonicalOrigin.parse(""))
        XCTAssertNil(CanonicalOrigin.parse("https://acme.myworkdayjobs.com/"))
        XCTAssertNil(CanonicalOrigin.parse("https://acme.myworkdayjobs.com/login"))
        XCTAssertNil(CanonicalOrigin.parse("https://acme.myworkdayjobs.com?next=/jobs"))
        XCTAssertNil(CanonicalOrigin.parse("https://acme.myworkdayjobs.com#signin"))
        XCTAssertNil(CanonicalOrigin.parse("https://user:pass@acme.myworkdayjobs.com"))
        XCTAssertNil(CanonicalOrigin.parse("https://acme.myworkdayjobs.com:443"))
        XCTAssertNil(CanonicalOrigin.parse("http://acme.myworkdayjobs.com:80"))
        XCTAssertNil(CanonicalOrigin.parse("javascript:alert(1)"))
        XCTAssertNil(CanonicalOrigin.parse("chrome-extension://abcdef"))
        XCTAssertNil(CanonicalOrigin.parse("https://acme.myworkdayjobs.com "))
    }

    func testKeychainLookupEnforcesExactOriginMatching() {
        let storedOrigin = "https://acme.myworkdayjobs.com"
        let expectedService = KeychainCredentialBroker.serviceName(forOrigin: storedOrigin)!
        let broker = KeychainCredentialBroker(
            evaluatePresence: { _, _ in (true, nil) },
            readItem: { service, _ in
                if service == expectedService {
                    return .found(StoredOriginCredential(
                        origin: storedOrigin,
                        username: "applicant@example.test",
                        password: "synthetic-test-password-123"
                    ))
                }
                return .notFound
            }
        )

        XCTAssertEqual(
            broker.lookupCredential(origin: "https://acme.myworkdayjobs.com"),
            .found(username: "applicant@example.test", password: "synthetic-test-password-123")
        )
        // Scheme mismatch fails closed.
        XCTAssertEqual(broker.lookupCredential(origin: "http://acme.myworkdayjobs.com"), .notFound)
        // Subdomain mismatch fails closed.
        XCTAssertEqual(broker.lookupCredential(origin: "https://sub.acme.myworkdayjobs.com"), .notFound)
        // Different host fails closed.
        XCTAssertEqual(broker.lookupCredential(origin: "https://evil.example.test"), .notFound)
        // Path / malformed origin rejected before Keychain read.
        XCTAssertEqual(broker.lookupCredential(origin: "https://acme.myworkdayjobs.com/login"), .invalidOrigin)
    }

    func testKeychainLookupFailsClosedWhenStoredOriginMismatches() {
        let broker = KeychainCredentialBroker(
            evaluatePresence: { _, _ in (true, nil) },
            readItem: { _, _ in
                .found(StoredOriginCredential(
                    origin: "https://other.myworkdayjobs.com",
                    username: "applicant@example.test",
                    password: "synthetic-test-password-456"
                ))
            }
        )
        XCTAssertEqual(broker.lookupCredential(origin: "https://acme.myworkdayjobs.com"), .notFound)
    }

    func testKeychainLookupFailsClosedWhenUserPresenceDenied() {
        final class Counter: @unchecked Sendable {
            private let lock = NSLock()
            private var _count = 0
            func inc() { lock.withLock { _count += 1 } }
            var value: Int { lock.withLock { _count } }
        }
        let reads = Counter()
        let broker = KeychainCredentialBroker(
            evaluatePresence: { _, _ in (false, nil) },
            readItem: { _, _ in
                reads.inc()
                return .found(StoredOriginCredential(
                    origin: "https://acme.myworkdayjobs.com",
                    username: "applicant@example.test",
                    password: "must-never-be-read"
                ))
            }
        )

        XCTAssertEqual(broker.lookupCredential(origin: "https://acme.myworkdayjobs.com"), .userDenied)
        XCTAssertEqual(reads.value, 0, "Keychain must not be queried when OS user presence is denied")
    }

    func testSecretValuesNeverAppearInDescriptionsOrErrors() {
        let secretUser = "synthetic-user-9912@example.test"
        let secretPass = "S3cr3t-P@ss-Never-Log-8821"
        let item = StoredOriginCredential(origin: "https://acme.myworkdayjobs.com", username: secretUser, password: secretPass)
        let result = CredentialLookupResult.found(username: secretUser, password: secretPass)

        for rendered in [String(describing: item), String(reflecting: item), String(describing: result), String(reflecting: result)] {
            XCTAssertFalse(rendered.contains(secretUser), "username leaked in \(rendered)")
            XCTAssertFalse(rendered.contains(secretPass), "password leaked in \(rendered)")
        }
    }

    func testNativeProtocolCredentialGetDispatchAndNoActivityLogSecret() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("vani-cred-test-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let store = BankStore(directory: dir)

        let secretUser = "synthetic-applicant@example.test"
        let secretPass = "Synthetic-Keychain-Secret-42"

        let allowBroker = KeychainCredentialBroker(
            evaluatePresence: { _, _ in (true, nil) },
            readItem: { service, _ in
                if service == KeychainCredentialBroker.serviceName(forOrigin: "https://acme.myworkdayjobs.com") {
                    return .found(StoredOriginCredential(
                        origin: "https://acme.myworkdayjobs.com",
                        username: secretUser,
                        password: secretPass
                    ))
                }
                return .notFound
            }
        )

        let ok = NativeProtocol.handle(
            ["op": "credentialGet", "origin": "https://acme.myworkdayjobs.com"],
            store: store,
            source: .chrome,
            credentials: allowBroker
        )
        XCTAssertEqual(ok["found"] as? Bool, true)
        XCTAssertEqual(ok["origin"] as? String, "https://acme.myworkdayjobs.com")
        XCTAssertEqual(ok["username"] as? String, secretUser)
        XCTAssertEqual(ok["password"] as? String, secretPass)

        let deniedBroker = KeychainCredentialBroker(
            evaluatePresence: { _, _ in (false, nil) },
            readItem: { _, _ in .notFound }
        )
        let denied = NativeProtocol.handle(
            ["op": "credentialGet", "origin": "https://acme.myworkdayjobs.com"],
            store: store,
            source: .chrome,
            credentials: deniedBroker
        )
        XCTAssertEqual(denied["code"] as? String, "user_denied")
        XCTAssertNil(denied["password"])

        let badOrigin = NativeProtocol.handle(
            ["op": "credentialGet", "origin": "https://acme.myworkdayjobs.com/signin"],
            store: store,
            source: .chrome,
            credentials: allowBroker
        )
        XCTAssertEqual(badOrigin["code"] as? String, "bad_request")

        let unsupported = NativeProtocol.handle(
            ["op": "credentialGet", "origin": "https://acme.myworkdayjobs.com"],
            store: store,
            source: .chrome
        )
        XCTAssertEqual(unsupported["code"] as? String, "unsupported")

        // Verify nothing in the store directory logged any secret value.
        let files = (try? FileManager.default.contentsOfDirectory(at: dir, includingPropertiesForKeys: nil)) ?? []
        for file in files {
            if let text = try? String(contentsOf: file, encoding: .utf8) {
                XCTAssertFalse(text.contains(secretUser))
                XCTAssertFalse(text.contains(secretPass))
            }
        }
    }
}
