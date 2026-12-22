import Foundation
import Security
import XCTest
@testable import VaniApplyKit

final class CredentialStoreTests: XCTestCase {
    func testOriginParsingAndCanonicalization() {
        let https = CredentialOrigin.parse("https://acme.myworkdayjobs.com")
        XCTAssertEqual(https?.scheme, "https")
        XCTAssertEqual(https?.host, "acme.myworkdayjobs.com")
        XCTAssertEqual(https?.port, 443)
        XCTAssertEqual(https?.canonical, "https://acme.myworkdayjobs.com")

        let customPort = CredentialOrigin.parse("https://portal.example.com:8443")
        XCTAssertEqual(customPort?.port, 8443)
        XCTAssertEqual(customPort?.canonical, "https://portal.example.com:8443")

        let http = CredentialOrigin.parse("http://localhost:3000")
        XCTAssertEqual(http?.scheme, "http")
        XCTAssertEqual(http?.host, "localhost")
        XCTAssertEqual(http?.port, 3000)
        XCTAssertEqual(http?.canonical, "http://localhost:3000")

        // Reject paths, queries, fragments, userinfo, non-canonical default ports, uppercase, non-http(s), control chars.
        for bad in [
            "",
            "https://acme.myworkdayjobs.com/",
            "https://acme.myworkdayjobs.com/login",
            "https://acme.myworkdayjobs.com?next=/",
            "https://acme.myworkdayjobs.com#top",
            "https://user:pass@acme.myworkdayjobs.com",
            "https://acme.myworkdayjobs.com:443",
            "http://example.com:80",
            "https://ACME.myworkdayjobs.com",
            "javascript:alert(1)",
            "file:///etc/passwd",
            "chrome-extension://abcdef",
            "https://acme.myworkdayjobs.com\n",
            "https://" + String(repeating: "a", count: 260) + ".com",
        ] {
            XCTAssertNil(CredentialOrigin.parse(bad), "expected invalid origin: \(bad)")
        }
    }

    func testKeychainQueryAttributesUseInternetPasswordAndSharedAccessGroup() throws {
        let store = KeychainCredentialStore(
            serviceIdentifier: KeychainCredentialStore.serviceIdentifier,
            accessGroup: "HAUHVD8M37.dev.vbcr.vani"
        )
        let origin = try XCTUnwrap(CredentialOrigin.parse("https://acme.myworkdayjobs.com"))
        let attrs = store.putAttributes(for: origin, username: "alice@example.test", password: "synthetic-password-1")

        XCTAssertEqual(attrs[kSecClass as String] as? String, kSecClassInternetPassword as String)
        XCTAssertEqual(attrs[kSecAttrServer as String] as? String, "acme.myworkdayjobs.com")
        XCTAssertEqual(attrs[kSecAttrProtocol as String] as? String, kSecAttrProtocolHTTPS as String)
        XCTAssertEqual(attrs[kSecAttrPort as String] as? Int, 443)
        XCTAssertEqual(attrs[kSecAttrPath as String] as? String, "")
        XCTAssertEqual(attrs[kSecAttrSecurityDomain as String] as? String, "dev.vbcr.vani.credentials")
        XCTAssertEqual(attrs[kSecAttrAccessGroup as String] as? String, "HAUHVD8M37.dev.vbcr.vani")
        XCTAssertEqual(attrs[kSecUseDataProtectionKeychain as String] as? Bool, true)
        XCTAssertEqual(attrs[kSecAttrAccount as String] as? String, "alice@example.test")
        XCTAssertEqual(attrs[kSecValueData as String] as? Data, Data("synthetic-password-1".utf8))
        XCTAssertEqual(attrs[kSecAttrComment as String] as? String, "https://acme.myworkdayjobs.com")
        XCTAssertEqual(attrs[kSecAttrAccessible as String] as? String, kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly as String)

        let list = store.listQuery()
        XCTAssertEqual(list[kSecClass as String] as? String, kSecClassInternetPassword as String)
        XCTAssertEqual(list[kSecAttrSecurityDomain as String] as? String, "dev.vbcr.vani.credentials")
        XCTAssertEqual(list[kSecAttrAccessGroup as String] as? String, "HAUHVD8M37.dev.vbcr.vani")
        XCTAssertEqual(list[kSecReturnAttributes as String] as? Bool, true)
        XCTAssertEqual(list[kSecReturnData as String] as? Bool, false)
    }

    func testNativeProtocolCredentialOpsIsolatedFromBankAndActivity() throws {
        let dir = try tempDir(self)
        let bankStore = BankStore(directory: dir)
        let credStore = InMemoryCredentialStore()

        // Initially empty.
        let list0 = NativeProtocol.handle(["op": "credListOrigins"], store: bankStore, source: .chrome, credentials: credStore)
        XCTAssertEqual(list0["origins"] as? [String], [])

        let missing = NativeProtocol.handle(["op": "credGet", "origin": "https://acme.myworkdayjobs.com"], store: bankStore, source: .chrome, credentials: credStore)
        XCTAssertEqual(missing["found"] as? Bool, false)

        // Chrome writes credential; Safari reads the exact same origin without re-entry.
        let put = NativeProtocol.handle(
            ["op": "credPut", "origin": "https://acme.myworkdayjobs.com", "username": "candidate@example.test", "password": "synthetic-secret-pw"],
            store: bankStore,
            source: .chrome,
            credentials: credStore
        )
        XCTAssertEqual(put["ok"] as? Bool, true)
        XCTAssertEqual(put["origin"] as? String, "https://acme.myworkdayjobs.com")

        let gotSafari = NativeProtocol.handle(
            ["op": "credGet", "origin": "https://acme.myworkdayjobs.com"],
            store: bankStore,
            source: .safari,
            credentials: credStore
        )
        XCTAssertEqual(gotSafari["found"] as? Bool, true)
        XCTAssertEqual(gotSafari["username"] as? String, "candidate@example.test")
        XCTAssertEqual(gotSafari["password"] as? String, "synthetic-secret-pw")

        // Different subdomain / port must NOT match.
        let otherSub = NativeProtocol.handle(
            ["op": "credGet", "origin": "https://other.myworkdayjobs.com"],
            store: bankStore,
            source: .safari,
            credentials: credStore
        )
        XCTAssertEqual(otherSub["found"] as? Bool, false)

        let list1 = NativeProtocol.handle(["op": "credListOrigins"], store: bankStore, source: .safari, credentials: credStore)
        XCTAssertEqual(list1["origins"] as? [String], ["https://acme.myworkdayjobs.com"])
        let items1 = try XCTUnwrap(list1["items"] as? [[String: Any]])
        XCTAssertEqual(items1.count, 1)
        XCTAssertEqual(items1[0]["origin"] as? String, "https://acme.myworkdayjobs.com")
        XCTAssertEqual(items1[0]["username"] as? String, "candidate@example.test")
        XCTAssertNil(items1[0]["password"])
        XCTAssertFalse((items1[0]["updatedAt"] as? String ?? "").isEmpty)

        // Delete removes item.
        let del = NativeProtocol.handle(
            ["op": "credDelete", "origin": "https://acme.myworkdayjobs.com"],
            store: bankStore,
            source: .chrome,
            credentials: credStore
        )
        XCTAssertEqual(del["ok"] as? Bool, true)
        XCTAssertEqual(del["removed"] as? Bool, true)

        let delAgain = NativeProtocol.handle(
            ["op": "credDelete", "origin": "https://acme.myworkdayjobs.com"],
            store: bankStore,
            source: .chrome,
            credentials: credStore
        )
        XCTAssertEqual(delAgain["ok"] as? Bool, true)
        XCTAssertEqual(delAgain["removed"] as? Bool, false)

        // Zero writes to bank.json or activity.jsonl.
        XCTAssertEqual(try bankStore.read().rev, 0)
        XCTAssertTrue(try bankStore.recentActivity().isEmpty)
        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.appendingPathComponent("bank.json").path))
        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.appendingPathComponent("activity.jsonl").path))
    }

    func testNativeProtocolCredentialValidationAndUnsupported() throws {
        let bankStore = BankStore(directory: try tempDir(self))
        let credStore = InMemoryCredentialStore()

        // Without a credential backend, returns unsupported.
        let unsupported = NativeProtocol.handle(["op": "credListOrigins"], store: bankStore, source: .chrome)
        XCTAssertEqual(unsupported["code"] as? String, "unsupported")

        // Malformed requests return bad_request.
        for bad: [String: Any] in [
            ["op": "credGet", "origin": "https://acme.myworkdayjobs.com/login"],
            ["op": "credPut", "origin": "https://acme.myworkdayjobs.com", "username": "", "password": "pw"],
            ["op": "credPut", "origin": "https://acme.myworkdayjobs.com", "username": "alice", "password": ""],
            ["op": "credPut", "origin": "https://acme.myworkdayjobs.com", "username": "bad\nuser", "password": "pw"],
            ["op": "credDelete", "origin": "not-an-origin"],
        ] {
            let reply = NativeProtocol.handle(bad, store: bankStore, source: .chrome, credentials: credStore)
            XCTAssertEqual(reply["code"] as? String, "bad_request", "expected bad_request for \(bad), got \(reply)")
        }
    }
}
