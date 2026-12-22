import XCTest
@testable import VaniApplyKit

/// Settings' model set-up: what an edit saves, what the provider form derives, and which keys a
/// launch and a live model list are given.
final class ModelSettingsTests: XCTestCase {
    private static let sentinel = "WORKFLOW-KEY-SENTINEL-not-a-real-key"

    /// The shape `vani config models` replies with, cut to two LLM providers, a custom gateway
    /// and two workflows. `llm` is the configured provider.
    private func reply(llm: String = "anthropic", model: String = "claude-opus-5-5", triage: String = "claude-sonnet-5-5",
                       resume: String = #""provider":"my-gw","model":"m-new","overridden":true"#,
                       gatewayPrice: Int = 1000,
                       keys: String = #"[{"service":"my-gw-api-key","env":"MY_GW_API_KEY"},{"service":"openrouter-api-key","env":"OPENROUTER_API_KEY"}]"#) -> String {
        #"{"decision":{"provider":"openrouter","model":"liquid/d1.3-ultra","choices":[{"id":"openrouter","label":"OpenRouter","model":"liquid/d1.3-ultra","host":"openrouter.ai","keychain_service":"openrouter-api-key","key_envs":["OPENROUTER_API_KEY"]},{"id":"subq","label":"SubQ Snap","model":"subq-snap-1.2","host":"api.subq.ai","keychain_service":"subq-api-key","key_envs":["SUBQ_API_KEY"]}]},"llm":{"provider":"\#(llm)","model":"\#(model)","triage_model":"\#(triage)","choices":[{"id":"anthropic","label":"Claude (Manvi)","type":"anthropic","default_model":"claude-opus-5-5","default_triage_model":"claude-sonnet-5-5","models":[{"id":"claude-opus-5-5","label":"Claude Opus 5.5","input_nano_usd_per_token":4000,"output_nano_usd_per_token":20000},{"id":"claude-sonnet-5-5","label":"Claude Sonnet 5.5","input_nano_usd_per_token":2000,"output_nano_usd_per_token":10000}]},{"id":"my-gw","label":"My GW","type":"openai_compat","base_url":"https://gw.example.com/v1","keychain_service":"my-gw-api-key","key_envs":["MY_GW_API_KEY"],"input_nano_usd_per_token":\#(gatewayPrice),"output_nano_usd_per_token":\#(gatewayPrice),"custom":true,"models":[{"id":"m-new"}]}]},"workflows":[{"workflow":"resume","label":"Resume","class":"llm","primary":true,\#(resume),"choices":[{"provider":"anthropic","label":"Claude","default_model":"claude-opus-5-5","models":["claude-opus-5-5"]},{"provider":"my-gw","label":"My GW","default_model":"m-new"}]},{"workflow":"cover","label":"Cover letters","class":"llm","provider":"anthropic","model":"claude-opus-5-5","choices":[{"provider":"my-gw","label":"My GW","default_model":"m-new"}]}],"keys":\#(keys)}"#
    }

    private func choices(_ json: String? = nil) throws -> ModelChoices {
        try JSONDecoder().decode(ModelChoices.self, from: Data((json ?? reply()).utf8))
    }

    /// An executable that prints `json` and records its arguments and the named variables.
    private func fake(_ json: String, status: Int = 0, variables: [String] = []) throws -> (URL, URL) {
        let dir = try tempDir(self)
        let bin = dir.appendingPathComponent("vani"), log = dir.appendingPathComponent("log"), body = dir.appendingPathComponent("reply")
        try Data(json.utf8).write(to: body)
        let vars = variables.map { "echo \"\($0)=${\($0)-unset}\" >> '\(log.path)'" }.joined(separator: "\n")
        try Data("#!/bin/sh\necho \"$*\" >> '\(log.path)'\n\(vars)\ncat '\(body.path)'\nexit \(status)\n".utf8).write(to: bin)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: bin.path)
        return (bin, log)
    }

    // MARK: the edits

    func testAnUntouchedDraftSavesNothing() throws {
        let d = ModelSettingsDraft(try choices())
        XCTAssertNil(d.selection)
        XCTAssertNil(d.problem)
        XCTAssertEqual(try choices().keyItems.first { $0.service == "my-gw-api-key" }?.title, "My GW API key")
        XCTAssertEqual(d.workflow("resume"), .init(provider: "my-gw", model: "m-new"))
        XCTAssertEqual(d.workflow("cover").provider, "", "a workflow on the default route shows Default")
    }

    func testAModelTheAppHasNeverSeenIsSaved() throws {
        var d = ModelSettingsDraft(try choices())
        d.draftModel = "  claude-opus-99-1 "
        d.decisionModel = "google/gemini-decision-9"
        XCTAssertNotNil(d.priceNotice, "an unknown price is said, not hidden")
        XCTAssertEqual(d.selection?.arguments, [
            "config", "models", "--set", "--decision-model", "google/gemini-decision-9",
            "--llm", "anthropic", "--model", "claude-opus-99-1", "--triage-model", "claude-sonnet-5-5",
        ])
        d.inputPrice = "$5"
        d.outputPrice = "0.25"
        XCTAssertNil(d.priceNotice)
        XCTAssertEqual(d.selection?.arguments.suffix(4), ["--input-price", "5000", "--output-price", "250"])
    }

    func testAPickedModelIsSavedWithItsPriceOnlyWhenUsed() throws {
        var d = ModelSettingsDraft(try choices())
        d.remember(.init(id: "picked", inputNanoUSD: 10, outputNanoUSD: 20, contextWindow: 1000), provider: "anthropic")
        XCTAssertNil(d.selection, "looking at a model changes nothing")
        d.draftModel = "picked"
        XCTAssertNil(d.priceNotice)
        XCTAssertEqual(d.selection?.saveModels, [SavedModel(provider: "anthropic", model: .init(id: "picked", inputNanoUSD: 10, outputNanoUSD: 20, contextWindow: 1000))])
        let args = try XCTUnwrap(d.selection?.arguments)
        let json = args[try XCTUnwrap(args.firstIndex(of: "--save-model")) + 1]
        let entry = try XCTUnwrap(try JSONSerialization.jsonObject(with: Data(json.utf8)) as? [String: Any])
        XCTAssertEqual(entry["provider"] as? String, "anthropic")
        XCTAssertEqual(entry["id"] as? String, "picked")
        XCTAssertEqual(entry["context_window"] as? Int, 1000)
    }

    func testProblemsStopASave() throws {
        let edits: [(inout ModelSettingsDraft) -> Void] = [
            { $0.draftModel = " " }, { $0.decisionModel = "" }, { $0.triageModel = "a b" }, { $0.inputPrice = "four" },
            { $0.setWorkflowModel("x\ty", for: "resume") }, { $0.outputPrice = "-1" }, { $0.outputPrice = "0" },
        ]
        for (i, edit) in edits.enumerated() {
            var d = ModelSettingsDraft(try choices())
            edit(&d)
            XCTAssertNotNil(d.problem, "edit \(i)")
            XCTAssertNil(d.selection, "edit \(i)")
        }
    }

    func testAnUnpricedCustomModelAsksForAPrice() throws {
        let unpriced = try choices(reply(gatewayPrice: 0))
        XCTAssertNil(ModelSettingsDraft(unpriced).problem, "what is saved is never a problem")
        var d = ModelSettingsDraft(unpriced)
        d.chooseLLMProvider("my-gw")
        XCTAssertTrue(d.problem?.contains("price") == true)
        d.inputPrice = "1"
        XCTAssertNotNil(d.problem, "one of the two is not enough")
        d.outputPrice = "2"
        XCTAssertNil(d.problem)
        var w = ModelSettingsDraft(unpriced)
        w.setWorkflowModel("other", for: "resume")
        XCTAssertTrue(w.problem?.contains("Resume") == true)
        w.remember(.init(id: "other", inputNanoUSD: 1, outputNanoUSD: 1), provider: "my-gw")
        XCTAssertNil(w.problem)
    }

    func testSwitchingProviderBringsItsModelsAndBack() throws {
        var d = ModelSettingsDraft(try choices())
        d.chooseLLMProvider("my-gw")
        XCTAssertEqual(d.draftModel, "m-new")
        d.chooseLLMProvider("anthropic")
        XCTAssertEqual(d.draftModel, "claude-opus-5-5")
        XCTAssertNil(d.selection)
        d.decisionModel = "edited"
        d.chooseDecisionProvider("subq")
        XCTAssertEqual(d.selection?.arguments, ["config", "models", "--set", "--decision", "subq", "--decision-model", "subq-snap-1.2"])
        d.chooseDecisionProvider("openrouter")
        XCTAssertEqual(d.decisionModel, "edited")
    }

    func testWorkflowEdits() throws {
        var d = ModelSettingsDraft(try choices())
        d.chooseWorkflowProvider("", for: "resume")
        d.chooseWorkflowProvider("my-gw", for: "cover")
        d.setWorkflowModel("brand-new", for: "cover")
        XCTAssertEqual(d.selection?.arguments, ["config", "models", "--set", "--workflow", "resume=default", "--workflow", "cover=my-gw:brand-new"])
    }

    func testAddingAProviderKeepsUnsavedEdits() throws {
        var d = ModelSettingsDraft(try choices())
        d.draftModel = "typed"
        d.setWorkflowModel("other", for: "resume")
        let now = d.rebased(on: try choices(reply().replacingOccurrences(of: #""id":"my-gw","label":"My GW""#, with: #""id":"my-gw","label":"Renamed""#)))
        XCTAssertEqual(now.draftModel, "typed")
        XCTAssertEqual(now.workflow("resume").model, "other")
        // What was not edited follows the new config.
        let moved = ModelSettingsDraft(try choices()).rebased(on: try choices(reply(model: "claude-sonnet-5-5")))
        XCTAssertEqual(moved.draftModel, "claude-sonnet-5-5")
        XCTAssertNil(moved.selection)
    }

    // MARK: prices

    func testPriceConversion() {
        for (text, nano) in [("4", 4000), ("$4.00", 4000), ("0.25", 250), (" 1000 ", 1_000_000), ("0.0001", 1)] as [(String, Int64)] {
            XCTAssertEqual(ModelPrice.nanoUSD(dollarsPerMillion: text), nano, text)
        }
        for bad in ["", "$", "0", "-4", "4 dollars", "1,5", "1e3", "1000.001", "٤", "NaN", String(repeating: "9", count: 300)] {
            XCTAssertNil(ModelPrice.nanoUSD(dollarsPerMillion: bad), bad)
        }
        XCTAssertNil(ModelPrice.nanoUSD(dollarsPerMillion: "1.2.3"), "two decimal points is not 1.2")
        for nano in [1, 250, 4000, 999_999] as [Int64] {
            XCTAssertEqual(ModelPrice.nanoUSD(dollarsPerMillion: ModelPrice.dollarsPerMillion(nano)), nano)
        }
    }

    // MARK: the provider form

    func testANameAndAnAddressAreEnough() {
        var d = ProviderDraft()
        XCTAssertNotNil(d.problem(existing: []))
        d.name = "Café Gateway #2"
        d.baseURL = " https://gw.example.com/v1 "
        XCTAssertNil(d.problem(existing: ["my-gw"]))
        XCTAssertEqual(d.spec.arguments, [
            "config", "models", "--add-provider", "cafe-gateway-2", "--provider-type", "openai_compat",
            "--provider-label", "Café Gateway #2", "--base-url", "https://gw.example.com/v1",
            "--key-env", "CAFE_GATEWAY_2_API_KEY", "--keychain-service", "cafe-gateway-2-api-key",
        ])
        XCTAssertNotNil(d.problem(existing: ["cafe-gateway-2"]), "a taken id is refused, never overwritten")
        for bad in ["", "gw.example.com", "ftp://gw.example.com", "https://"] {
            d.baseURL = bad
            XCTAssertNotNil(d.problem(existing: []), bad)
        }
        d.baseURL = "https://gw.example.com"
        d.name = "日本"
        XCTAssertNotNil(d.problem(existing: []), "no id can be made from the name")
    }

    func testDerivedKeyNamesAreAlwaysValid() {
        for name in ["x", "9 lives", "--a--b--", String(repeating: "long name ", count: 30), "UPPER_case.dot"] {
            var d = ProviderDraft()
            d.name = name
            XCTAssertTrue(Keychain.isValidModelService(d.keychainService), "\(name): \(d.keychainService)")
            XCTAssertTrue(Keychain.isAllowedModelKeyService(d.keychainService), name)
            XCTAssertNotNil(d.keyEnv.range(of: "^[A-Z_][A-Z0-9_]*$", options: .regularExpression), "\(name): \(d.keyEnv)")
        }
    }

    func testALocalServerNeedsNoKey() {
        var d = ProviderDraft()
        d.apply(.ollama)
        XCTAssertNil(d.problem(existing: []))
        XCTAssertFalse(d.spec.arguments.contains("--key-env"))
        XCTAssertEqual(d.spec.baseURL, "http://localhost:11434/v1")
    }

    func testEditingSendsWhatWasEmptiedAndKeepsTheID() throws {
        var d = ProviderDraft(try XCTUnwrap(choices().llm.choices.last))
        XCTAssertNil(d.problem(existing: ["my-gw"]))
        d.name = "Renamed"
        d.needsKey = false
        let args = d.spec.arguments
        XCTAssertEqual(args[3], "my-gw")
        XCTAssertEqual(args[try XCTUnwrap(args.firstIndex(of: "--keychain-service")) + 1], "")
        XCTAssertEqual(args[try XCTUnwrap(args.firstIndex(of: "--key-env")) + 1], "")
        XCTAssertFalse(args.contains("--default-model"), "a field the form does not hold is left alone")
    }

    // MARK: keys

    private func runner(_ json: String, keys: DraftRunner.KeySource, reads: Reads, key: @escaping @Sendable (String) throws -> String?) throws -> (DraftRunner, URL) {
        let (bin, _) = try fake(json)
        return (DraftRunner(vaniBinary: bin, keys: keys, keychainTimeout: 1, key: { nil }, decisionKey: { "or-test" }, aiStudioKey: { nil },
                            workflowKey: { reads.add($0); return try key($0) }), bin)
    }

    private final class Reads: @unchecked Sendable {
        private let lock = NSLock()
        private var seen: [String] = []
        func add(_ s: String) { lock.withLock { seen.append(s) } }
        var all: [String] { lock.withLock { seen } }
    }

    private func launcher() throws -> URL { try fake("").0 }

    func testAWorkflowProvidersKeyReachesTheLaunch() throws {
        let reads = Reads()
        let (r, _) = try runner(reply(), keys: .anthropicAccount(try launcher()), reads: reads) { _ in Self.sentinel }
        guard case let .launch(l) = r.prepare(["run-once"], withDecisionKey: true) else { return XCTFail("refused") }
        XCTAssertEqual(l.environment["MY_GW_API_KEY"], Self.sentinel)
        XCTAssertEqual(l.environment["OPENROUTER_API_KEY"], "or-test")
        XCTAssertEqual(reads.all, ["my-gw-api-key"], "each key is read once, the decision key by its own lookup")
        XCTAssertFalse(l.arguments.contains { $0.contains(Self.sentinel) })
    }

    func testAMissingWorkflowKeyDoesNotStopTheRun() throws {
        let lookups: [@Sendable (String) throws -> String?] = [{ _ in nil }, { _ in "  " }, { _ in throw BankError("denied") }, { _ in Thread.sleep(forTimeInterval: 3); return "late" }]
        for (i, key) in lookups.enumerated() {
            let (r, _) = try runner(reply(), keys: .anthropicAccount(try launcher()), reads: Reads(), key: key)
            guard case let .launch(l) = r.prepare(["run-once"], withDecisionKey: true) else { return XCTFail("lookup \(i) refused the launch") }
            XCTAssertNil(l.environment["MY_GW_API_KEY"], "lookup \(i)")
        }
    }

    func testNoKeychainReadsNoWorkflowKey() throws {
        let reads = Reads()
        let (r, _) = try runner(reply(), keys: .noKey, reads: reads) { _ in Self.sentinel }
        guard case let .launch(l) = r.prepare(["run-once"], withDecisionKey: true) else { return XCTFail("refused") }
        XCTAssertNil(l.environment["MY_GW_API_KEY"])
        XCTAssertEqual(reads.all, [])
    }

    func testAKeyRouteCannotReadAnotherKeychainItem() throws {
        let reads = Reads()
        let keys = #"[{"service":"anthropic-api-key","env":"X"},{"service":"login password","env":"Y"},{"service":"","env":"Z"}]"#
        let (r, _) = try runner(reply(keys: keys), keys: .anthropicAccount(try launcher()), reads: reads) { _ in Self.sentinel }
        guard case let .launch(l) = r.prepare(["run-once"], withDecisionKey: true) else { return XCTFail("refused") }
        XCTAssertEqual(reads.all, [])
        XCTAssertFalse(l.environment.values.contains(Self.sentinel))
    }

    func testClaudeOnOneWorkflowStillGetsItsAccount() throws {
        let claude = #""provider":"anthropic","model":"claude-opus-5-5","overridden":true"#
        let json = reply(llm: "", model: "", triage: "", resume: claude)
        let account = try launcher()
        let (r, _) = try runner(json, keys: .anthropicAccount(account), reads: Reads()) { _ in nil }
        guard case let .launch(l) = r.prepare(["run-once"], withDecisionKey: true) else { return XCTFail("refused") }
        XCTAssertEqual(l.program, account)
        // Without anthropic-account the rest of the run still goes ahead.
        let (none, bin) = try runner(json, keys: .anthropicAccount(nil), reads: Reads()) { _ in nil }
        guard case let .launch(direct) = none.prepare(["run-once"], withDecisionKey: true) else { return XCTFail("refused") }
        XCTAssertEqual(direct.program, bin)
    }

    func testMovingAWorkflowRestartsTheDaemon() throws {
        let paths = ScheduleAgent.resolve(DraftSettings(vaniConfig: "/tmp/none/config.json", vaniStateDir: "/tmp/none/state"))
        func print(_ json: String) throws -> String { ScheduleAgent.fingerprint(DraftSettings(), paths, vaniBinary: try fake(json).0) }
        XCTAssertEqual(try print(reply()), try print(reply()))
        XCTAssertNotEqual(try print(reply()), try print(reply(keys: "[]")), "the daemon holds the keys it started with")
    }

    // MARK: the live list

    private let listing = #"{"provider":"my-gw","models":[{"id":"alpha-1","label":"Alpha One"},{"id":"beta-2"}],"truncated":true}"#

    func testCatalogPassesTheKeyInTheEnvironmentOnly() throws {
        let gateway = try XCTUnwrap(choices().llm.choices.last)
        let (bin, log) = try fake(listing, variables: ["MY_GW_API_KEY", "VANI_NO_KEYCHAIN"])
        let c = try ModelCatalogClient(vaniBinary: bin, launcher: nil, key: { $0 == "my-gw-api-key" ? Self.sentinel : nil }).load(gateway)
        XCTAssertEqual(c.models.map(\.id), ["alpha-1", "beta-2"])
        XCTAssertTrue(c.truncated)
        XCTAssertEqual(c.matching("one ALPHA").map(\.id), ["alpha-1"])
        XCTAssertEqual(c.matching("  ").count, 2)
        XCTAssertEqual(c.matching("gamma").count, 0)
        XCTAssertEqual(try String(contentsOf: log, encoding: .utf8),
                       "config models --catalog my-gw\nMY_GW_API_KEY=\(Self.sentinel)\nVANI_NO_KEYCHAIN=1\n")
    }

    func testClaudesListIsReadThroughItsAccount() throws {
        let claude = try XCTUnwrap(choices().llm.choices.first)
        let (account, log) = try fake(listing)
        let vani = URL(fileURLWithPath: "/opt/vani/vani")
        _ = try ModelCatalogClient(vaniBinary: vani, account: "work", launcher: account, key: { _ in XCTFail("Claude's key is never read here"); return nil }).load(claude)
        XCTAssertEqual(try String(contentsOf: log, encoding: .utf8).trimmingCharacters(in: .newlines),
                       AnthropicAccount.execArguments(account: "work", command: vani, arguments: ["config", "models", "--catalog", "anthropic"]).joined(separator: " "))
        XCTAssertThrowsError(try ModelCatalogClient(vaniBinary: vani, account: "a b; c", launcher: account, key: { _ in nil }).load(claude))
    }

    func testCatalogFailuresAreSaid() throws {
        let all = try choices().llm.choices, gateway = try XCTUnwrap(all.last), claude = try XCTUnwrap(all.first)
        func message(_ json: String, status: Int = 0, _ p: ModelChoices.LLMProvider? = nil, key: String? = "k") throws -> String {
            let (bin, _) = try fake(json, status: status)
            var text = ""
            XCTAssertThrowsError(try ModelCatalogClient(vaniBinary: bin, launcher: nil, key: { _ in key }).load(p ?? gateway)) { text = String(describing: $0) }
            return text
        }
        XCTAssertTrue(try message(#"{"provider":"my-gw","models":null,"error":"HTTP 401","code":"runtime"}"#, status: 1).contains("HTTP 401"))
        XCTAssertTrue(try message("not json").contains("My GW"))
        XCTAssertTrue(try message(listing, status: 1).contains("My GW"), "a failed exit is never read as a list")
        XCTAssertTrue(try message(listing, key: nil).contains("Save an API key for My GW"))
        XCTAssertTrue(try message(listing, claude).contains("anthropic-account"))
    }

    // MARK: against the real vani

    /// Every argument the app sends is accepted by build/vani, and its reply decodes with the
    /// new id, the custom provider and the workflow in place: no rebuild for any of them.
    func testTheRealVaniTakesNewModelsAndProviders() throws {
        let vani = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("build/vani")
        guard FileManager.default.isExecutableFile(atPath: vani.path) else { throw XCTSkip("no Go vani at \(vani.path); build it to run the contract test") }
        let dir = try tempDir(self)
        let config = dir.appendingPathComponent("config.json").path, state = dir.appendingPathComponent("state").path
        let made = VaniProcess.run(vani, arguments: ["init"], environment: VaniProcess.environment(configPath: config, stateDir: state), timeout: 30, maxOutputBytes: 1 << 16)
        XCTAssertEqual(made.status, 0)
        let client = ModelSwitchClient(vaniBinary: vani, configPath: config, stateDir: state, timeout: 60)

        var provider = ProviderDraft()
        provider.name = "My Gateway"
        provider.baseURL = "https://gw.example.com/v1"
        var edits = ModelSettingsDraft(try client.saveProvider(provider.spec))
        edits.chooseLLMProvider("anthropic")
        edits.draftModel = "claude-opus-99-1"
        edits.decisionModel = "google/gemini-decision-9"
        edits.chooseWorkflowProvider("my-gateway", for: "resume")
        edits.remember(.init(id: "m-new", inputNanoUSD: 1000, outputNanoUSD: 2000, contextWindow: 128_000), provider: "my-gateway")
        edits.setWorkflowModel("m-new", for: "resume")

        let now = try client.save(try XCTUnwrap(edits.selection, edits.problem ?? ""))
        XCTAssertEqual(now.llm.model, "claude-opus-99-1")
        XCTAssertEqual(now.decision.model, "google/gemini-decision-9")
        XCTAssertEqual(now.workflows.first { $0.workflow == "resume" }?.model, "m-new")
        XCTAssertTrue(now.keyRoutes.contains(ModelKeyRoute(service: "my-gateway-api-key", envVar: "MY_GATEWAY_API_KEY")))
        XCTAssertEqual(now.llm.choices.first { $0.id == "my-gateway" }?.models.first?.contextWindow, 128_000)
        XCTAssertNil(ModelSettingsDraft(now).selection, "what was saved shows as saved")

        XCTAssertThrowsError(try client.removeProvider(id: "my-gateway"), "a provider in use is kept")
        var back = ModelSettingsDraft(now)
        back.chooseWorkflowProvider("", for: "resume")
        _ = try client.save(try XCTUnwrap(back.selection))
        XCTAssertNil(try client.removeProvider(id: "my-gateway").llm.choices.first { $0.id == "my-gateway" })
    }
}
