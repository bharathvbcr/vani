import Foundation
import XCTest
@testable import VaniApplyKit

/// A stand-in for `vani draft`: reports what it was given without echoing the key.
func fakeVani(_ t: XCTestCase, body: String? = nil) throws -> URL {
    let dir = try tempDir(t)
    let url = dir.appendingPathComponent("vani")
    let script = body ?? """
    #!/bin/sh
    \(fakeConfigModelsShell)
    [ "$1" = "draft" ] || { echo '{"error":"wrong subcommand","code":"bad_request"}'; exit 1; }
    input=$(cat)
    case "$input" in *slow*) sleep 5 ;; esac
    case "$input" in *fail*) echo '{"error":"today is spent","code":"budget_exhausted"}'; exit 1 ;; esac
    k=unset
    [ -n "$ANTHROPIC_API_KEY" ] && k=set
    [ "$ANTHROPIC_API_KEY" = "launcher-key" ] && k=match
    printf '{"draft":"key=%s cfg=%s state=%s ws=%s inherited=%s","model":"claude-opus-5-5","evidence_items":2}\\n' \
      "$k" "${VANI_CONFIG:-none}" "${VANI_STATE_DIR:-none}" "${ANTHROPIC_WORKSPACE_ID:-none}" "${VANI_APPLY_TEST_INHERITED:-none}"
    """
    try Data(script.utf8).write(to: url)
    try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: url.path)
    return url
}

/// A stand-in for Manvi's `anthropic-account`. It records its argv and what key
/// environment it was handed (one line each, in `args`), answers `list --json`,
/// and for `exec` adds its own key and replaces itself with the command after
/// `--`, as the real one does. `refuse` makes it fail the way the real one does
/// on a machine with no ~/.anthropic-accounts.
struct FakeLauncher {
    let url: URL
    let argsFile: URL

    /// Its argv, or nil when it never ran.
    var recordedArguments: [String]? {
        guard let text = try? String(contentsOf: argsFile, encoding: .utf8) else { return nil }
        let lines = text.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        return Array(lines.dropFirst().dropLast())
    }

    /// What key environment the launcher itself was started with.
    var handedKey: String? {
        (try? String(contentsOf: argsFile, encoding: .utf8))?.split(separator: "\n").first.map(String.init)
    }
}

func fakeLauncher(_ t: XCTestCase, refuse: Bool = false, list: String = #"[{"name":"org200"},{"name":"org500","workspace":"wrkspc_01Test"}]"#) throws -> FakeLauncher {
    let dir = try tempDir(t)
    let url = dir.appendingPathComponent("anthropic-account")
    let args = dir.appendingPathComponent("args")
    let script = """
    #!/bin/sh
    printf 'key=%s ws=%s\\n' "${ANTHROPIC_API_KEY:-unset}" "${ANTHROPIC_WORKSPACE_ID:-unset}" > '\(args.path)'
    for a in "$@"; do printf '%s\\n' "$a" >> '\(args.path)'; done
    \(refuse ? "echo 'anthropic-account: no account registry at /home/.anthropic-accounts.' >&2; echo 'For each Console organisation, store its key under a name' >&2; exit 1" : "")
    if [ "$1" = "list" ]; then echo '\(list)'; exit 0; fi
    [ "$1" = "exec" ] || exit 2
    while [ $# -gt 0 ] && [ "$1" != "--" ]; do shift; done
    shift
    ANTHROPIC_API_KEY=launcher-key exec "$@"
    """
    try Data(script.utf8).write(to: url)
    try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: url.path)
    return FakeLauncher(url: url, argsFile: args)
}

/// A Vani config file naming `provider` (nil writes an llm block without one).
func vaniConfig(_ t: XCTestCase, provider: String?) throws -> String {
    let url = try tempDir(t).appendingPathComponent("config.json")
    let llm = provider.map { #"{"provider":"\#($0)","model":"m"}"# } ?? #"{"model":"m"}"#
    try Data(#"{"version":1,"watchlist":[],"llm":\#(llm),"future_key":{"x":1}}"#.utf8).write(to: url)
    return url.path
}

final class DraftingTests: XCTestCase {
    func testRunsVaniWithAMinimalEnvironmentAndNoKeyOfItsOwn() throws {
        // Nothing in this process's environment reaches vani: neither an
        // inherited variable nor an Anthropic key or workspace set here.
        setenv("VANI_APPLY_TEST_INHERITED", "leaked", 1)
        setenv("ANTHROPIC_API_KEY", "leaked-key", 1)
        setenv("ANTHROPIC_WORKSPACE_ID", "wrkspc_leaked", 1)
        defer { unsetenv("VANI_APPLY_TEST_INHERITED"); unsetenv("ANTHROPIC_API_KEY"); unsetenv("ANTHROPIC_WORKSPACE_ID") }
        let r = DraftRunner(vaniBinary: try fakeVani(self), configPath: "/cfg.json", stateDir: "/state")
        let reply = r.run(DraftRequest(question: "Why us?"))
        XCTAssertNil(reply.error)
        XCTAssertEqual(reply.draft, "key=unset cfg=/cfg.json state=/state ws=none inherited=none")
        XCTAssertEqual(reply.model, "claude-opus-5-5")
        XCTAssertEqual(reply.evidence_items, 2)
    }

    func testNoKeyAndDefaultPaths() throws {
        let r = DraftRunner(vaniBinary: try fakeVani(self))
        XCTAssertEqual(r.run(DraftRequest(question: "Why us?")).draft, "key=unset cfg=none state=none ws=none inherited=none")
    }

    func testAnthropicConfigStartsVaniThroughAnthropicAccount() throws {
        setenv("ANTHROPIC_API_KEY", "leaked-key", 1)
        defer { unsetenv("ANTHROPIC_API_KEY") }
        let vani = try fakeVani(self), cfg = try vaniConfig(self, provider: "anthropic")

        let chosen = try fakeLauncher(self)
        let reply = DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(chosen.url), account: "org500")
            .run(DraftRequest(question: "Why us?"))
        XCTAssertNil(reply.error)
        XCTAssertEqual(reply.draft, "key=match cfg=\(cfg) state=none ws=none inherited=none", "the key is the launcher's")
        XCTAssertEqual(chosen.recordedArguments, ["exec", "--account", "org500", "--", vani.path, "draft"])
        XCTAssertEqual(chosen.handedKey, "key=unset ws=unset", "Swift hands the launcher no key and no workspace")

        let byDefault = try fakeLauncher(self)
        XCTAssertEqual(DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(byDefault.url))
            .run(DraftRequest(question: "q")).draft, "key=match cfg=\(cfg) state=none ws=none inherited=none")
        XCTAssertEqual(byDefault.recordedArguments, ["exec", "--", vani.path, "draft"], "no account: the launcher picks")
    }

    func testOtherProvidersAndUnreadableConfigsSkipTheLauncher() throws {
        let vani = try fakeVani(self)
        let dir = try tempDir(self)
        let oversized = dir.appendingPathComponent("big.json")
        try Data(#"{"llm":{"provider":"anthropic"},"pad":""#.utf8 + Data(repeating: 0x61, count: VaniConfig.maxBytes) + Data(#""}"#.utf8)).write(to: oversized)
        let malformed = dir.appendingPathComponent("bad.json")
        try Data(#"{"llm":{"provider":"anthropic""#.utf8).write(to: malformed)
        let wrongType = dir.appendingPathComponent("type.json")
        try Data(#"{"llm":{"provider":7}}"#.utf8).write(to: wrongType)

        for cfg in [try vaniConfig(self, provider: "gemini"), try vaniConfig(self, provider: nil), try vaniConfig(self, provider: "Anthropic"),
                    "/nonexistent/config.json", oversized.path, malformed.path, wrongType.path, dir.path] {
            let launcher = try fakeLauncher(self)
            // A gemini config's launch carries the AI Studio key (injected: no test reads the
            // real Keychain); the other configs never ask for it.
            let reply = DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(launcher.url), account: "org500",
                                    aiStudioKey: { "test-ai-studio-key" })
                .run(DraftRequest(question: "q"))
            XCTAssertEqual(reply.draft, "key=unset cfg=\(cfg) state=none ws=none inherited=none", cfg)
            XCTAssertNil(launcher.recordedArguments, "\(cfg): the launcher must not run")
        }
        XCTAssertEqual(try ModelSwitchClient(vaniBinary: vani, configPath: try vaniConfig(self, provider: "anthropic")).load().llm.provider, "anthropic")
    }

    /// A code the app has never heard of (vani's `ungrounded`, a draft refused for a
    /// figure nobody showed the model) is the host's own reply, passed on whole.
    func testAHostCodeTheAppDoesNotKnowReachesTheCallerWhole() throws {
        let vani = try fakeVani(self, body: """
        #!/bin/sh
        cat >/dev/null
        echo '{"error":"draft: the draft says \\"73%\\"","code":"ungrounded"}'
        exit 1
        """)
        let reply = DraftRunner(vaniBinary: vani).run(DraftRequest(question: "q"))
        XCTAssertEqual(reply.code, "ungrounded")
        XCTAssertNil(reply.draft)
        XCTAssertEqual(reply.error, #"draft: the draft says "73%""#)
        let job = DraftRunner(vaniBinary: vani).runJob(.draft, input: Data(#"{"question":"q"}"#.utf8))
        let object = try JSONSerialization.jsonObject(with: job) as? [String: Any]
        XCTAssertEqual(object?["code"] as? String, "ungrounded")
    }

    /// vani says what an ungrounded draft held unbacked (`kind`): it rides the reply to the page and the app
    /// words it. A missing, unknown or misplaced kind reads as the general wording and never fails the reply.
    func testAnUngroundedReplyNamesWhatWasUnbacked() throws {
        let vani = try fakeVani(self, body: """
        #!/bin/sh
        cat >/dev/null
        echo '{"error":"draft: the draft says \\"PhD\\"","code":"ungrounded","kind":"credential"}'
        exit 1
        """)
        let reply = DraftRunner(vaniBinary: vani).run(DraftRequest(question: "q"))
        XCTAssertEqual(reply.kind, "credential")
        XCTAssertEqual(reply.asJSONObject["kind"] as? String, "credential")
        XCTAssertTrue(try XCTUnwrap(reply.ungroundedText).contains("a credential"))
        let job = DraftRunner(vaniBinary: vani).runJob(.draft, input: Data(#"{"question":"q"}"#.utf8))
        XCTAssertEqual((try JSONSerialization.jsonObject(with: job) as? [String: Any])?["kind"] as? String, "credential")
    }

    func testEachKindIsWordedAndNoneSaysItCitedAFigureWhenItDidNot() {
        let named = ["figure": "a figure", "years": "years of experience", "credential": "a credential", "acronym": "an acronym"]
        for (kind, words) in named {
            let text = DraftReply(error: "e", code: "ungrounded", kind: kind).ungroundedText
            XCTAssertTrue(text?.contains(words) == true, kind)
            XCTAssertTrue(text?.hasSuffix("Try again, or write this answer yourself.") == true, kind)
        }
        XCTAssertFalse(DraftReply(error: "e", code: "ungrounded", kind: "credential").ungroundedText?.contains("figure") ?? true)
        for kind in [nil, "", "mystery", "Figure"] as [String?] {
            let text = DraftReply(error: "e", code: "ungrounded", kind: kind).ungroundedText
            XCTAssertTrue(text?.contains("a credential or an acronym") == true, "\(kind ?? "nil")")
        }
        XCTAssertNil(DraftReply(error: "e", code: "timeout", kind: "figure").ungroundedText)
        XCTAssertNil(DraftReply(draft: "d").ungroundedText)
        XCTAssertNil(DraftReply(error: "e", code: "ungrounded").asJSONObject["kind"])
    }

    func testNoKeyNeverUsesTheLauncherEvenForAnthropic() throws {
        let cfg = try vaniConfig(self, provider: "anthropic")
        XCTAssertEqual(DraftRunner(vaniBinary: try fakeVani(self), configPath: cfg, keys: .noKey, account: "org500")
            .run(DraftRequest(question: "q")).draft, "key=unset cfg=\(cfg) state=none ws=none inherited=none")
    }

    func testAnAnthropicRunWithoutTheLauncherFailsInsteadOfGoingKeyless() throws {
        let vani = try fakeVani(self), cfg = try vaniConfig(self, provider: "anthropic")
        let notInstalled = DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(nil)).run(DraftRequest(question: "q"))
        XCTAssertEqual(notInstalled.code, "account")
        XCTAssertTrue(notInstalled.error?.contains("/opt/homebrew/bin/anthropic-account") == true, notInstalled.error ?? "")
        let gone = DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(URL(fileURLWithPath: "/nonexistent/anthropic-account")))
        XCTAssertEqual(gone.run(DraftRequest(question: "q")).code, "account")
        // A gemini config needs no launcher, installed or not: it needs the AI Studio key instead.
        XCTAssertNil(DraftRunner(vaniBinary: vani, configPath: try vaniConfig(self, provider: "gemini"), keys: .anthropicAccount(nil),
                                 aiStudioKey: { "test-ai-studio-key" })
            .run(DraftRequest(question: "q")).error)
    }

    /// `vani resume` asks the model which bullets fit the job, so it starts like a draft:
    /// through anthropic-account, which adds the key. With no key (`.noKey`) it runs vani
    /// itself and vani builds the owner's base resume; with the launcher missing it is
    /// refused like a draft rather than quietly going untailored.
    func testAResumeJobGetsTheModelKeyLikeADraft() throws {
        let vani = try fakeVani(self, body: """
        #!/bin/sh
        \(fakeConfigModelsShell)
        [ "$1" = "resume" ] || { echo '{"error":"wrong subcommand","code":"bad_request"}'; exit 1; }
        cat > /dev/null
        printf '{"pdf":"JVBERi0=","name":"Resume_Acme.pdf","bytes":5,"key":"%s"}\\n' "${ANTHROPIC_API_KEY:-unset}"
        """)
        let cfg = try vaniConfig(self, provider: "anthropic")
        // The request is the posting alone: the owner's name and contact lines are not part of it (rkb prints its own header).
        let input = Data(#"{"job":{"description":"d"}}"#.utf8)
        final class Count: @unchecked Sendable { let lock = NSLock(); var n = 0; func bump() { lock.lock(); n += 1; lock.unlock() } }

        let launcher = try fakeLauncher(self)
        let asked = Count()
        let viaLauncher = DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(launcher.url), key: { asked.bump(); return "should-not-be-read" })
        var reply = try XCTUnwrap(JSONSerialization.jsonObject(with: viaLauncher.runJob(.resume, input: input)) as? [String: Any])
        XCTAssertEqual(reply["name"] as? String, "Resume_Acme.pdf", "\(reply)")
        XCTAssertEqual(reply["key"] as? String, "launcher-key", "the model key reaches vani resume through the launcher")
        XCTAssertTrue(launcher.recordedArguments?.contains("resume") == true, "the launcher ran vani resume")
        XCTAssertEqual(asked.n, 0, "a resume takes no decision key, so the Keychain is not read")

        let keyless = try fakeLauncher(self)
        reply = try XCTUnwrap(JSONSerialization.jsonObject(with: DraftRunner(vaniBinary: vani, configPath: cfg, keys: .noKey).runJob(.resume, input: input)) as? [String: Any])
        XCTAssertEqual(reply["key"] as? String, "unset", "with no key, vani builds the base resume")
        XCTAssertNil(keyless.recordedArguments)

        reply = try XCTUnwrap(JSONSerialization.jsonObject(with: DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(URL(fileURLWithPath: "/nonexistent/anthropic-account"))).runJob(.resume, input: input)) as? [String: Any])
        XCTAssertEqual(reply["code"] as? String, "account", "a missing launcher is refused, as for a draft")
        XCTAssertEqual(JobKind.resume.timeout, 375)
        XCTAssertEqual(JobKind.resume.maxRequestBytes, 128 * 1024)
        XCTAssertTrue(JobKind.resume.usesModel, "a resume asks the model which bullets fit the job")
        // The largest PDF, base64-encoded, fits the reply cap, and the cap fits Chrome's 1 MiB native reply.
        XCTAssertGreaterThan(JobKind.resume.maxReplyBytes, (ResumeStore.maxBytes + 2) / 3 * 4 + 4096)
        XCTAssertLessThan(JobKind.resume.maxReplyBytes, NativeMessaging.maxReplyBytes - 4096)
        XCTAssertTrue(JobKind.draft.usesModel && JobKind.suggest.usesModel)
    }

    func testABadSavedAccountNeverReachesTheLauncher() throws {
        let vani = try fakeVani(self), cfg = try vaniConfig(self, provider: "anthropic")
        for bad in ["--repo", "a b", "../org", "org\n500", String(repeating: "a", count: 65)] {
            let launcher = try fakeLauncher(self)
            let reply = DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(launcher.url), account: bad).run(DraftRequest(question: "q"))
            XCTAssertEqual(reply.code, "account", bad)
            XCTAssertNil(launcher.recordedArguments, bad)
        }
    }

    func testTheLaunchersRefusalBecomesAnAccountReply() throws {
        let vani = try fakeVani(self), cfg = try vaniConfig(self, provider: "anthropic")
        let reply = DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(try fakeLauncher(self, refuse: true).url))
            .run(DraftRequest(question: "q"))
        XCTAssertEqual(reply.code, "account")
        XCTAssertTrue(reply.error?.hasPrefix("anthropic-account: no account registry") == true, reply.error ?? "")
        XCTAssertNil(reply.draft)

        // vani's own failure after the launcher handed over stays vani's.
        let crashing = try fakeVani(self, body: "#!/bin/sh\n\(fakeConfigModelsShell)\ncat >/dev/null\necho 'panic: boom' >&2\nexit 2\n")
        XCTAssertEqual(DraftRunner(vaniBinary: crashing, configPath: cfg, keys: .anthropicAccount(try fakeLauncher(self).url))
            .run(DraftRequest(question: "q")).code, "provider")
        // So is the coded reply vani writes after the launcher handed over.
        XCTAssertEqual(DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(try fakeLauncher(self).url))
            .run(DraftRequest(question: "fail")).code, "budget_exhausted")
        XCTAssertNil(AnthropicAccount.refusal(in: Data("anthropic-account: warning: no fallback key\npanic\n".utf8)))
        XCTAssertNil(AnthropicAccount.refusal(in: Data()))
    }

    func testAccountComesFromDraftSettings() throws {
        let vani = try fakeVani(self), cfg = try vaniConfig(self, provider: "anthropic")
        let launcher = try fakeLauncher(self)
        let set = DraftSettings(vaniConfig: cfg, anthropicAccount: "org200").runner(vaniBinary: vani, keys: .anthropicAccount(launcher.url), jarvis: .absent)
        XCTAssertEqual(set.run(DraftRequest(question: "q")).draft, "key=match cfg=\(cfg) state=none ws=none inherited=none")
        XCTAssertEqual(launcher.recordedArguments, ["exec", "--account", "org200", "--", vani.path, "draft"])

        let unset = try fakeLauncher(self)
        _ = DraftSettings(vaniConfig: cfg).runner(vaniBinary: vani, keys: .anthropicAccount(unset.url), jarvis: .absent).run(DraftRequest(question: "q"))
        XCTAssertEqual(unset.recordedArguments, ["exec", "--", vani.path, "draft"])
        XCTAssertEqual(DraftSettings(vaniConfig: cfg).runner(vaniBinary: vani, jarvis: .absent).keys, .anthropicAccount(AnthropicAccount.locate()),
                       "the default runner uses the installed launcher")
    }

    func testFailuresBecomeCodedReplies() throws {
        let vani = try fakeVani(self)
        XCTAssertEqual(DraftRunner(vaniBinary: URL(fileURLWithPath: "/nonexistent/vani")).run(DraftRequest(question: "q")).code, "config")
        XCTAssertEqual(DraftRunner(vaniBinary: vani).run(DraftRequest(question: "fail")).code, "budget_exhausted")

        let slow = DraftRunner(vaniBinary: vani, timeout: 1)
        let started = Date()
        XCTAssertEqual(slow.run(DraftRequest(question: "slow")).code, "timeout")
        XCTAssertLessThan(Date().timeIntervalSince(started), 4, "the timeout must stop the child")

        // Through the launcher the timeout still stops vani, which it became.
        let throughLauncher = DraftRunner(vaniBinary: vani, configPath: try vaniConfig(self, provider: "anthropic"),
                                          keys: .anthropicAccount(try fakeLauncher(self).url), timeout: 1)
        let again = Date()
        XCTAssertEqual(throughLauncher.run(DraftRequest(question: "slow")).code, "timeout")
        XCTAssertLessThan(Date().timeIntervalSince(again), 4)

        let garbage = try fakeVani(self, body: "#!/bin/sh\ncat >/dev/null\necho not-json\n")
        XCTAssertEqual(DraftRunner(vaniBinary: garbage).run(DraftRequest(question: "q")).code, "provider")
    }

    func testListsTheLaunchersAccounts() throws {
        XCTAssertEqual(try AnthropicAccount.list(launcher: try fakeLauncher(self).url), ["org200", "org500"])
        XCTAssertEqual(try AnthropicAccount.list(launcher: try fakeLauncher(self, list: "[]").url), [])
        XCTAssertEqual(try AnthropicAccount.list(launcher: try fakeLauncher(self, list: #"[{"name":"ok"},{"name":"not ok"}]"#).url), ["ok"])
        XCTAssertThrowsError(try AnthropicAccount.list(launcher: try fakeLauncher(self, refuse: true).url)) {
            XCTAssertTrue(String(describing: $0).contains("no account registry"), String(describing: $0))
        }
        XCTAssertThrowsError(try AnthropicAccount.list(launcher: try fakeLauncher(self, list: "not json").url))
        XCTAssertThrowsError(try AnthropicAccount.list(launcher: URL(fileURLWithPath: "/nonexistent/anthropic-account")))
        let listed = try fakeLauncher(self)
        _ = try AnthropicAccount.list(launcher: listed.url)
        XCTAssertEqual(listed.recordedArguments, ["list", "--json"])
    }

    func testLocatesTheFirstInstalledLauncher() throws {
        let a = try fakeLauncher(self).url, b = try fakeLauncher(self).url
        let missing = URL(fileURLWithPath: "/nonexistent/anthropic-account")
        XCTAssertEqual(AnthropicAccount.locate(candidates: [missing, b, a]), b)
        XCTAssertNil(AnthropicAccount.locate(candidates: [missing]))
        XCTAssertEqual(AnthropicAccount.candidates.map(\.path),
                       [NSHomeDirectory() + "/.local/bin/anthropic-account", "/opt/homebrew/bin/anthropic-account"])
    }

    func testAccountNames() {
        for ok in ["org200", "Org.500", "a_b-c", String(repeating: "a", count: 64)] { XCTAssertTrue(AnthropicAccount.isValidName(ok), ok) }
        for bad in ["", "a b", "a/b", "-", "--account", "é", "a\0b", String(repeating: "a", count: 65)] {
            XCTAssertFalse(AnthropicAccount.isValidName(bad), bad)
        }
    }

    func testRequestFromBrowserIsStrict() throws {
        XCTAssertEqual(try DraftRunner.request(from: ["question": "Why?", "job": ["company": "Modal"], "max_words": 100]),
                       DraftRequest(question: "Why?", job: .init(company: "Modal"), maxWords: 100))
        XCTAssertEqual(try DraftRunner.request(from: ["question": "Why?", "job": ["company": "Modal"], "max_words": 100, "attempt": 2]),
                       DraftRequest(question: "Why?", job: .init(company: "Modal"), maxWords: 100, attempt: 2))
        for bad: Any? in [nil, "Why?", ["question": 3], ["question": "Why?", "answers": ["x"]], ["job": [:]],
                          ["question": "Why?", "attempt": "2"], ["question": "Why?", "attempt": 9], ["question": "Why?", "attempt": -1]] {
            XCTAssertThrowsError(try DraftRunner.request(from: bad), "\(String(describing: bad))")
        }
        let zero = try JSONEncoder().encode(DraftRequest(question: "Why?", attempt: 0))
        XCTAssertFalse(String(data: zero, encoding: .utf8)!.contains("attempt"))
        let two = try JSONEncoder().encode(DraftRequest(question: "Why?", attempt: 2))
        XCTAssertTrue(String(data: two, encoding: .utf8)!.contains("\"attempt\":2"))
    }

    func testProtocolDraftOp() throws {
        let store = BankStore(directory: try tempDir(self))
        let req: [String: Any] = ["op": "draft", "request": ["question": "Why us?"]]

        let safari = NativeProtocol.handle(req, store: store, source: .safari)
        XCTAssertEqual(safari["code"] as? String, "unsupported")

        let drafter = DraftRunner(vaniBinary: try fakeVani(self))
        let chrome = NativeProtocol.handle(req, store: store, source: .chrome, drafter: drafter)
        XCTAssertEqual(chrome["draft"] as? String, "key=unset cfg=none state=none ws=none inherited=none")

        let bad = NativeProtocol.handle(["op": "draft", "request": ["question": "Why?", "extra": 1]], store: store, source: .chrome, drafter: drafter)
        XCTAssertEqual(bad["code"] as? String, "bad_request")

        let log = try store.recentActivity()
        XCTAssertEqual(log.count, 1, "only a run that reached vani is logged")
        XCTAssertEqual(log.first?.event, .draft)
        XCTAssertEqual(log.first?.counts, ["drafted": 1])
        XCTAssertNil(log.first?.host)
        let raw = try String(contentsOf: store.directory.appendingPathComponent("activity.jsonl"), encoding: .utf8)
        XCTAssertFalse(raw.contains("Why us"), "the question must not reach the log")
    }

    func testDraftSettingsRoundTripAndValidation() throws {
        let dir = try tempDir(self)
        XCTAssertEqual(try DraftSettings.load(from: dir), DraftSettings())
        try DraftSettings(vaniConfig: "/a/config.json", vaniStateDir: "/a/state").save(to: dir)
        XCTAssertEqual(try DraftSettings.load(from: dir), DraftSettings(vaniConfig: "/a/config.json", vaniStateDir: "/a/state"))
        let mode = try (FileManager.default.attributesOfItem(atPath: dir.appendingPathComponent("draft-settings.json").path)[.posixPermissions] as! NSNumber).intValue
        XCTAssertEqual(mode, 0o600)
        XCTAssertThrowsError(try DraftSettings(vaniConfig: "relative/config.json").save(to: dir))
    }

    /// B2-9: a missing file is the defaults; a present but corrupt one is a named error, and every
    /// launch path built from it refuses instead of running against the default config and account.
    func testCorruptDraftSettingsAreANamedErrorAndEveryRunnerRefuses() throws {
        let vani = URL(fileURLWithPath: "/x/vani")
        let missing = try tempDir(self)
        XCTAssertEqual(try DraftSettings.load(from: missing), DraftSettings())
        XCTAssertNil(DraftSettings.runner(loadingFrom: missing, vaniBinary: vani, keys: .noKey).refusal)

        for (name, body) in [("truncated", "{nope"), ("empty", ""), ("wrong type", #"{"vaniConfig":5}"#), ("array", "[]")] {
            let dir = try tempDir(self)
            try Data(body.utf8).write(to: dir.appendingPathComponent("draft-settings.json"))
            XCTAssertThrowsError(try DraftSettings.load(from: dir), name) { error in
                XCTAssertTrue(error is DraftSettings.LoadError, "\(name): \(error)")
            }
            let runner = DraftSettings.runner(loadingFrom: dir, vaniBinary: vani, keys: .noKey)
            XCTAssertEqual(runner.refusal?.code, "settings", name)
            guard case let .refused(reply) = runner.prepare(["draft"], usesModel: false) else { return XCTFail("\(name): launched") }
            XCTAssertEqual(reply.code, "settings")
            XCTAssertTrue(reply.error?.contains("draft-settings.json") == true)
            let job = try JSONSerialization.jsonObject(with: runner.runJob(.draft, input: Data("{}".utf8))) as? [String: Any]
            XCTAssertEqual(job?["code"] as? String, "settings", name)
            let jobs = DraftSettings.jobsBackend(loadingFrom: dir, vaniBinary: vani)
            XCTAssertThrowsError(try jobs.markApplied(key: "gh:acme:1"), name)
            XCTAssertThrowsError(try jobs.find(url: "https://example.com/a"), name)
            XCTAssertThrowsError(try jobs.ingest(payload: Data("{}".utf8)), name)
        }

        // An unreadable (not merely absent) path is also an error: a directory where the file belongs.
        let dirAsFile = try tempDir(self)
        try FileManager.default.createDirectory(at: dirAsFile.appendingPathComponent("draft-settings.json"), withIntermediateDirectories: true)
        XCTAssertThrowsError(try DraftSettings.load(from: dirAsFile))

        // The host's draft op answers code "settings" through the protocol, never runs vani.
        let store = BankStore(directory: try tempDir(self))
        try Data("{nope".utf8).write(to: store.directory.appendingPathComponent("draft-settings.json"))
        let drafter = DraftSettings.runner(loadingFrom: store.directory, vaniBinary: vani, keys: .noKey)
        let reply = NativeProtocol.handle(["op": "draft", "request": ["question": "q"]], store: store, source: .chrome, drafter: drafter)
        XCTAssertEqual(reply["code"] as? String, "settings")
    }

    func testDraftSettingsAccount() throws {
        let dir = try tempDir(self)
        // A file saved before accounts existed keeps its paths; its workspace
        // id is dropped, because the account's registry line carries it now.
        try Data(#"{"vaniConfig":"/a/config.json","vaniStateDir":"/a/state","anthropicWorkspace":"wrkspc_01Old"}"#.utf8)
            .write(to: dir.appendingPathComponent("draft-settings.json"))
        XCTAssertEqual(try DraftSettings.load(from: dir), DraftSettings(vaniConfig: "/a/config.json", vaniStateDir: "/a/state"))

        try DraftSettings(anthropicAccount: "  org500\n").save(to: dir)
        XCTAssertEqual(try DraftSettings.load(from: dir).anthropicAccount, "org500", "saved trimmed")
        let saved = try String(contentsOf: dir.appendingPathComponent("draft-settings.json"), encoding: .utf8)
        XCTAssertFalse(saved.contains("anthropicWorkspace"))
        for bad in ["org 500", "../org", "org\0x", String(repeating: "w", count: 65)] {
            XCTAssertThrowsError(try DraftSettings(anthropicAccount: bad).save(to: dir), bad)
        }
        XCTAssertEqual(try DraftSettings.load(from: dir).anthropicAccount, "org500", "a refused save leaves the file alone")
    }

    func testRunJobAutofillDraftAndSuggestForwardJarvisEnvironment() throws {
        let dir = try tempDir(self)
        let vani = dir.appendingPathComponent("vani")
        let script = """
        #!/bin/sh
        printf '{"bin":"%s","root":"%s","bank":"%s"}\n' "$VANI_JARVIS_BINARY" "$VANI_JARVIS_ROOT" "$VANI_JARVIS_BANK"
        """
        try Data(script.utf8).write(to: vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: vani.path)

        let jarvis = JarvisLocation(binary: "/opt/jarvis/bin/jarvis", root: "/opt/jarvis", bank: "/opt/jarvis/build/jarvis-bank")
        let runner = DraftRunner(vaniBinary: vani, keys: .noKey, jarvis: .configured(jarvis))

        for (kind, payload) in [
            (JobKind.autofill, #"{"provider":"claude-code"}"#),
            (JobKind.draft, #"{"question":"Why?"}"#),
            (JobKind.suggest, #"{"fields":[]}"#),
            (JobKind.resume, #"{"job":{"description":"Build"}}"#),
        ] {
            let data = runner.runJob(kind, input: Data(payload.utf8))
            let obj = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any], "kind=\(kind.rawValue)")
            XCTAssertEqual(obj["bin"] as? String, jarvis.binary, "kind=\(kind.rawValue)")
            XCTAssertEqual(obj["root"] as? String, jarvis.root, "kind=\(kind.rawValue)")
            XCTAssertEqual(obj["bank"] as? String, jarvis.bank, "kind=\(kind.rawValue)")
        }
    }

    func testRunDraftForwardsJarvisEnvironmentWhenConfigured() throws {
        let dir = try tempDir(self)
        let vani = dir.appendingPathComponent("vani")
        let script = """
        #!/bin/sh
        printf '{"draft":"%s|%s|%s","model":"m","evidence_items":0}\n' "$VANI_JARVIS_BINARY" "$VANI_JARVIS_ROOT" "$VANI_JARVIS_BANK"
        """
        try Data(script.utf8).write(to: vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: vani.path)

        let req = DraftRequest(question: "Why Acme?", job: .init(company: "Acme", title: "Engineer", description: "Build distributed systems."))
        let jarvis = JarvisLocation(binary: "/opt/jarvis/bin/jarvis", root: "/opt/jarvis", bank: "/opt/jarvis/build/jarvis-bank")
        let withJarvis = DraftRunner(vaniBinary: vani, keys: .noKey, jarvis: .configured(jarvis)).run(req)
        XCTAssertEqual(withJarvis.draft, "\(jarvis.binary)|\(jarvis.root)|\(jarvis.bank)")

        let withoutJarvis = DraftRunner(vaniBinary: vani, keys: .noKey, jarvis: .absent).run(req)
        XCTAssertEqual(withoutJarvis.draft, "||")
    }

    func testJarvisLocationLoadDistinguishesAbsentConfiguredAndBroken() throws {
        let dir = try tempDir(self)
        let rootDir = dir.appendingPathComponent("jarvis-root", isDirectory: true)
        try FileManager.default.createDirectory(at: rootDir, withIntermediateDirectories: true)
        let bin = dir.appendingPathComponent("jarvis-bin")
        try Data("#!/bin/sh\nexit 0\n".utf8).write(to: bin)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: bin.path)
        let bank = dir.appendingPathComponent("jarvis-bank")
        try Data("#!/bin/sh\nexit 0\n".utf8).write(to: bank)

        // 1. Empty store and empty env -> .absent.
        let storeDir = dir.appendingPathComponent("store", isDirectory: true)
        try FileManager.default.createDirectory(at: storeDir, withIntermediateDirectories: true)
        XCTAssertEqual(JarvisLocation.load(from: storeDir, environment: [:]), .absent)

        // 2. Valid jarvis.json -> .configured.
        let jarvisFile = storeDir.appendingPathComponent(JarvisLocation.fileName)
        let validJSON = #"{"binary":"\#(bin.path)","root":"\#(rootDir.path)","bank":"\#(bank.path)"}"#
        try Data(validJSON.utf8).write(to: jarvisFile)
        XCTAssertEqual(
            JarvisLocation.load(from: storeDir, environment: [:]),
            .configured(JarvisLocation(binary: bin.path, root: rootDir.path, bank: bank.path))
        )

        // 3. Invalid JSON -> .broken.
        try Data("{not-json".utf8).write(to: jarvisFile)
        if case .broken = JarvisLocation.load(from: storeDir, environment: [:]) {
        } else {
            XCTFail("expected invalid jarvis.json to load as .broken")
        }

        // 4. Moved / missing binary -> .broken.
        let missingBinJSON = #"{"binary":"\#(dir.path)/moved-jarvis","root":"\#(rootDir.path)"}"#
        try Data(missingBinJSON.utf8).write(to: jarvisFile)
        if case .broken = JarvisLocation.load(from: storeDir, environment: [:]) {
        } else {
            XCTFail("expected missing binary in jarvis.json to load as .broken")
        }

        // 5. Non-executable binary -> .broken.
        let nonExec = dir.appendingPathComponent("non-exec-jarvis")
        try Data("#!/bin/sh\n".utf8).write(to: nonExec)
        try FileManager.default.setAttributes([.posixPermissions: 0o644], ofItemAtPath: nonExec.path)
        let nonExecJSON = #"{"binary":"\#(nonExec.path)","root":"\#(rootDir.path)"}"#
        try Data(nonExecJSON.utf8).write(to: jarvisFile)
        if case .broken = JarvisLocation.load(from: storeDir, environment: [:]) {
        } else {
            XCTFail("expected non-executable binary in jarvis.json to load as .broken")
        }

        // 6. Missing root directory -> .broken.
        let missingRootJSON = #"{"binary":"\#(bin.path)","root":"\#(dir.path)/missing-root"}"#
        try Data(missingRootJSON.utf8).write(to: jarvisFile)
        if case .broken = JarvisLocation.load(from: storeDir, environment: [:]) {
        } else {
            XCTFail("expected missing root in jarvis.json to load as .broken")
        }

        // 7. ContactsMarker without jarvis.json -> .broken.
        try FileManager.default.removeItem(at: jarvisFile)
        ContactsMarker.write(in: storeDir)
        if case .broken = JarvisLocation.load(from: storeDir, environment: [:]) {
        } else {
            XCTFail("expected ContactsMarker without jarvis.json to load as .broken")
        }

        // 8. Broken VANI_JARVIS_* environment variable -> .broken (even when jarvis.json is valid).
        try Data(validJSON.utf8).write(to: jarvisFile)
        if case .broken = JarvisLocation.load(from: storeDir, environment: ["VANI_JARVIS_BINARY": "relative/jarvis", "VANI_JARVIS_ROOT": rootDir.path]) {
        } else {
            XCTFail("expected invalid VANI_JARVIS_* env vars to load as .broken")
        }
    }

    func testBrokenJarvisRefusesAllModelLaunchesWithoutSpawningVani() throws {
        let dir = try tempDir(self)
        let ranMarker = dir.appendingPathComponent("vani-ran")
        let vani = dir.appendingPathComponent("vani")
        let script = """
        #!/bin/sh
        echo ran > '\(ranMarker.path)'
        echo '{"draft":"should not run","model":"m","evidence_items":0}'
        """
        try Data(script.utf8).write(to: vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: vani.path)

        let storeDir = dir.appendingPathComponent("store", isDirectory: true)
        try FileManager.default.createDirectory(at: storeDir, withIntermediateDirectories: true)
        try Data(#"{"binary":"/nonexistent/jarvis","root":"/nonexistent"}"#.utf8)
            .write(to: storeDir.appendingPathComponent(JarvisLocation.fileName))

        let runner = DraftSettings.runner(loadingFrom: storeDir, vaniBinary: vani, keys: .noKey)

        // Direct draft run refuses with code "unavailable".
        let req = DraftRequest(question: "Why Acme?", job: .init(company: "Acme"))
        let draftReply = runner.run(req)
        XCTAssertEqual(draftReply.code, "unavailable")
        XCTAssertNil(draftReply.draft)

        // Every model-backed job (including claude-code autofill and resume) refuses with code "unavailable".
        for (kind, payload) in [
            (JobKind.autofill, #"{"provider":"claude-code"}"#),
            (JobKind.draft, #"{"question":"Why?"}"#),
            (JobKind.suggest, #"{"fields":[]}"#),
            (JobKind.resume, #"{"job":{"description":"Build"}}"#),
        ] {
            let data = runner.runJob(kind, input: Data(payload.utf8))
            let obj = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any], "kind=\(kind.rawValue)")
            XCTAssertEqual(obj["code"] as? String, "unavailable", "kind=\(kind.rawValue)")
            XCTAssertNotNil(obj["error"], "kind=\(kind.rawValue)")
        }

        XCTAssertFalse(FileManager.default.fileExists(atPath: ranMarker.path), "broken Jarvis must refuse before spawning vani")

        // Non-model commands (usesModel: false) still prepare cleanly even when Jarvis is broken.
        switch runner.prepare(["jobs", "resume", "use", "--json", "gh:acme:1", "v1"], usesModel: false) {
        case .launch(let launch):
            XCTAssertNil(launch.environment["VANI_JARVIS_BINARY"])
        case .refused(let reply):
            XCTFail("non-model launch should not be refused on broken Jarvis: \(reply)")
        }
    }

    func testVaniConfigAutofillProviderDecodingAndFallbacks() throws {
        let dir = try tempDir(self)
        func writeConfig(_ name: String, _ json: String) throws -> String {
            let url = dir.appendingPathComponent(name)
            try Data(json.utf8).write(to: url)
            return url.path
        }

        XCTAssertEqual(VaniConfig.autofillProvider(configPath: try writeConfig("claude.json", #"{"autofill":{"provider":"claude-code"}}"#)), "claude-code")
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: try writeConfig("agy.json", #"{"autofill":{"provider":"antigravity"}}"#)), "antigravity")
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: try writeConfig("manvi.json", #"{"autofill":{"provider":"manvi"}}"#)), "manvi")
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: try writeConfig("empty.json", #"{"autofill":{"provider":""}}"#)), "claude-code")
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: try writeConfig("missing-key.json", #"{"autofill":{}}"#)), "claude-code")
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: try writeConfig("missing-section.json", #"{"llm":{"provider":"anthropic"}}"#)), "claude-code")
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: try writeConfig("malformed.json", #"{"autofill":{"provider":"manvi""#)), "claude-code")
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: try writeConfig("wrong-type.json", #"{"autofill":{"provider":7}}"#)), "claude-code")

        let oversized = dir.appendingPathComponent("big.json")
        try Data(#"{"autofill":{"provider":"manvi"},"pad":""#.utf8 + Data(repeating: 0x61, count: VaniConfig.maxBytes) + Data(#""}"#.utf8)).write(to: oversized)
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: oversized.path), "claude-code")
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: "/nonexistent/vani/config.json"), "claude-code")
        XCTAssertEqual(VaniConfig.autofillProvider(configPath: dir.path), "claude-code")
    }

    func testAutofillRunJobResolvesDefaultProviderBeforeCredentialChecks() throws {
        let vani = try fakeVani(self, body: """
        #!/bin/sh
        \(fakeConfigModelsShell)
        [ "$1" = "autofill" ] || { echo '{"error":"wrong subcommand","code":"bad_request"}'; exit 1; }
        cat >/dev/null
        printf '{"ok":true,"anthropic":"%s","gemini":"%s"}\\n' "${ANTHROPIC_API_KEY:-unset}" "${GEMINI_API_KEY:-unset}"
        """)
        let dir = try tempDir(self)
        func writeConfig(_ name: String, _ json: String) throws -> String {
            let url = dir.appendingPathComponent(name)
            try Data(json.utf8).write(to: url)
            return url.path
        }
        func run(_ runner: DraftRunner, _ json: String) throws -> [String: Any] {
            try XCTUnwrap(JSONSerialization.jsonObject(with: runner.runJob(.autofill, input: Data(json.utf8))) as? [String: Any])
        }

        // 1. llm.provider = anthropic with missing anthropic-account launcher:
        //    default (claude-code) and antigravity launch vani directly for omitted or empty "provider".
        let anthropicDefault = try writeConfig("anthropic-default.json", #"{"llm":{"provider":"anthropic","model":"m"}}"#)
        let anthropicClaude = try writeConfig("anthropic-claude.json", #"{"llm":{"provider":"anthropic","model":"m"},"autofill":{"provider":"claude-code"}}"#)
        let anthropicAgy = try writeConfig("anthropic-agy.json", #"{"llm":{"provider":"anthropic","model":"m"},"autofill":{"provider":"antigravity"}}"#)
        let malformedCfg = try writeConfig("malformed.json", #"{"llm":{"provider":"anthropic""#)

        for cfg in [anthropicDefault, anthropicClaude, anthropicAgy, malformedCfg, "/nonexistent/vani/config.json"] {
            let runner = DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(nil))
            for payload in [#"{"v":1}"#, #"{"v":1,"provider":""}"#] {
                let reply = try run(runner, payload)
                XCTAssertEqual(reply["ok"] as? Bool, true, "cfg=\(cfg) payload=\(payload) reply=\(reply)")
                XCTAssertEqual(reply["anthropic"] as? String, "unset", "cfg=\(cfg) payload=\(payload)")
            }
        }

        // 2. llm.provider = anthropic, autofill.provider = manvi:
        //    omitted or empty "provider" requires anthropic-account (refused when missing, uses launcher when present),
        //    while an explicit CLI provider still bypasses the launcher.
        let anthropicManvi = try writeConfig("anthropic-manvi.json", #"{"llm":{"provider":"anthropic","model":"m"},"autofill":{"provider":"manvi"}}"#)
        let missingLauncher = DraftRunner(vaniBinary: vani, configPath: anthropicManvi, keys: .anthropicAccount(nil))
        for payload in [#"{"v":1}"#, #"{"v":1,"provider":""}"#] {
            let reply = try run(missingLauncher, payload)
            XCTAssertEqual(reply["code"] as? String, "account", "payload=\(payload) reply=\(reply)")
        }
        let explicitCLI = try run(missingLauncher, #"{"v":1,"provider":"claude-code"}"#)
        XCTAssertEqual(explicitCLI["ok"] as? Bool, true, "\(explicitCLI)")

        let launcher = try fakeLauncher(self)
        let withLauncher = DraftRunner(vaniBinary: vani, configPath: anthropicManvi, keys: .anthropicAccount(launcher.url))
        let manviReply = try run(withLauncher, #"{"v":1}"#)
        XCTAssertEqual(manviReply["ok"] as? Bool, true, "\(manviReply)")
        XCTAssertEqual(manviReply["anthropic"] as? String, "launcher-key")
        XCTAssertEqual(launcher.recordedArguments, ["exec", "--", vani.path, "autofill"])

        // 3. llm.provider = gemini with missing Keychain gemini-api-key:
        //    default (claude-code) and antigravity never read Keychain and launch vani directly.
        let geminiDefault = try writeConfig("gemini-default.json", #"{"llm":{"provider":"gemini","model":"m"}}"#)
        let geminiAgy = try writeConfig("gemini-agy.json", #"{"llm":{"provider":"gemini","model":"m"},"autofill":{"provider":"antigravity"}}"#)
        for cfg in [geminiDefault, geminiAgy] {
            let runner = DraftRunner(vaniBinary: vani, configPath: cfg, keys: .anthropicAccount(nil),
                                     aiStudioKey: { XCTFail("CLI autofill must not read gemini-api-key from Keychain"); return nil })
            for payload in [#"{"v":1}"#, #"{"v":1,"provider":""}"#] {
                let reply = try run(runner, payload)
                XCTAssertEqual(reply["ok"] as? Bool, true, "cfg=\(cfg) payload=\(payload) reply=\(reply)")
                XCTAssertEqual(reply["gemini"] as? String, "unset", "cfg=\(cfg) payload=\(payload)")
            }
        }

        // 4. llm.provider = gemini, autofill.provider = manvi:
        //    missing gemini-api-key refuses with code "keychain"; present key passes GEMINI_API_KEY.
        let geminiManvi = try writeConfig("gemini-manvi.json", #"{"llm":{"provider":"gemini","model":"m"},"autofill":{"provider":"manvi"}}"#)
        let missingGeminiKey = DraftRunner(vaniBinary: vani, configPath: geminiManvi, keys: .anthropicAccount(nil), aiStudioKey: { nil })
        for payload in [#"{"v":1}"#, #"{"v":1,"provider":""}"#] {
            let reply = try run(missingGeminiKey, payload)
            XCTAssertEqual(reply["code"] as? String, "keychain", "payload=\(payload) reply=\(reply)")
        }
        let withGeminiKey = DraftRunner(vaniBinary: vani, configPath: geminiManvi, keys: .anthropicAccount(nil), aiStudioKey: { "test-gemini-key" })
        let geminiOk = try run(withGeminiKey, #"{"v":1}"#)
        XCTAssertEqual(geminiOk["ok"] as? Bool, true, "\(geminiOk)")
        XCTAssertEqual(geminiOk["gemini"] as? String, "test-gemini-key")

        // 5. Jarvis PII guard remains enforced on omitted-provider autofill even when usesModel is false.
        let brokenJarvisRunner = DraftRunner(vaniBinary: vani, configPath: anthropicDefault, keys: .anthropicAccount(nil), jarvis: .broken("missing"))
        let jarvisRefusal = try run(brokenJarvisRunner, #"{"v":1}"#)
        XCTAssertEqual(jarvisRefusal["code"] as? String, "unavailable", "\(jarvisRefusal)")
    }
}
