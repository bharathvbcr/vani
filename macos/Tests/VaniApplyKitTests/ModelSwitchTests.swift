import Security
import XCTest
@testable import VaniApplyKit

final class ModelSwitchTests: XCTestCase {
    private let vani = URL(fileURLWithPath: "/opt/vani/vani")
    private static let sentinel = "MODEL-KEY-SENTINEL-not-a-real-key"
    private var sentinel: String { Self.sentinel }

    /// `vani config models --set --decision gemini --llm gemini --model gemini-4-hydrogen`, as the
    /// Go command printed it on 2026-11-17 (cmd/vani configmodels.go).
    static let reply = #"""
    {"decision":{"provider":"gemini","model":"gemini-decision-1","choices":[{"id":"openrouter","label":"Liquid (OpenRouter)","model":"liquid/d1.2-ultra","host":"openrouter.ai","keychain_service":"openrouter-api-key","key_envs":["OPENROUTER_API_KEY"]},{"id":"subq","label":"SubQ Snap","model":"subq-snap-1.2","host":"api.subq.ai","keychain_service":"subq-api-key","key_envs":["SUBQ_API_KEY"]},{"id":"gemini","label":"Gemini Decision (AI Studio)","model":"gemini-decision-1","host":"generativelanguage.googleapis.com","keychain_service":"gemini-api-key","key_envs":["GEMINI_API_KEY","GOOGLE_API_KEY"]}]},"llm":{"provider":"gemini","model":"gemini-4-hydrogen","triage_model":"gemini-4-hydrogen","choices":[{"id":"anthropic","label":"Claude (Manvi)","models":[{"id":"claude-opus-5-5","label":"Claude Opus 5.5","input_nano_usd_per_token":4000,"output_nano_usd_per_token":20000},{"id":"claude-sonnet-5-5","label":"Claude Sonnet 5.5","input_nano_usd_per_token":2000,"output_nano_usd_per_token":10000},{"id":"claude-haiku-5-5","label":"Claude Haiku 5.5","input_nano_usd_per_token":500,"output_nano_usd_per_token":2500}]},{"id":"gemini","label":"Google AI Studio","keychain_service":"gemini-api-key","key_envs":["GEMINI_API_KEY","GOOGLE_API_KEY"],"models":[{"id":"gemini-4-hydrogen","label":"Gemini 4 Hydrogen","input_nano_usd_per_token":1500,"output_nano_usd_per_token":7500}]}]}}
    """#

    private func config(_ json: String) throws -> String {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("model-switch-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("config.json")
        try Data(json.utf8).write(to: file)
        return file.path
    }

    // MARK: the reply

    func testDecodesTheGoReplyAndListsEachKeyOnce() throws {
        let c = try JSONDecoder().decode(ModelChoices.self, from: Data(Self.reply.utf8))
        XCTAssertEqual(c.decision.provider, "gemini")
        XCTAssertEqual(c.decision.choices.map(\.id), ["openrouter", "subq", "gemini"])
        XCTAssertEqual(c.llm.choices.map(\.id), ["anthropic", "gemini"])
        XCTAssertEqual(c.llm.choices[0].keychainService, "", "Claude's key stays with anthropic-account")
        XCTAssertEqual(c.llm.choices[0].keyEnvs, [])
        XCTAssertEqual(c.llm.choices[1].keyEnvs, ["GEMINI_API_KEY", "GOOGLE_API_KEY"])
        XCTAssertEqual(c.decisionKeyRoute, .aiStudio)
        XCTAssertEqual(c.llmKeyRoute, .aiStudio)
        XCTAssertEqual(c.llm.triageModel, "gemini-4-hydrogen")
        let items = c.keyItems
        XCTAssertEqual(items.map(\.service), [Keychain.openRouterService, Keychain.subqService, Keychain.geminiService])
        XCTAssertEqual(items[2].usedBy, ["Gemini Decision (AI Studio)", "Google AI Studio"], "one AI Studio key serves both")
        XCTAssertEqual(items.map(\.title), ["OpenRouter API key", "SubQ API key", "Google AI Studio API key"])
        // The Go table's items are exactly the ones Settings may write.
        XCTAssertEqual(Set(items.map(\.service)), Set(Keychain.modelKeyServices))
        // Legacy replies without readiness or autofill decode cleanly with nil optional fields.
        XCTAssertNil(c.decision.readiness)
        XCTAssertNil(c.llm.readiness)
        XCTAssertNil(c.autofill)
    }

    func testDecodesReplyWithAIReadinessAndAutofill() throws {
        let json = #"""
        {
          "decision": {
            "provider": "openrouter",
            "model": "liquid/d1.3-ultra",
            "choices": [
              {"id":"openrouter","label":"Liquid (OpenRouter)","model":"liquid/d1.3-ultra","host":"openrouter.ai","keychain_service":"openrouter-api-key","key_envs":["OPENROUTER_API_KEY"]}
            ],
            "readiness": {
              "configured": true,
              "ready": false,
              "status": "key_missing",
              "provider": "openrouter",
              "model": "liquid/d1.3-ultra",
              "key_envs": ["OPENROUTER_API_KEY"],
              "keychain_service": "openrouter-api-key",
              "detail": "OPENROUTER_API_KEY is unset; login Keychain item \"openrouter-api-key\" not found"
            }
          },
          "llm": {
            "provider": "",
            "model": "",
            "triage_model": "",
            "choices": [
              {"id":"anthropic","label":"Claude (Manvi)","models":[{"id":"claude-sonnet-5-5","label":"Claude Sonnet 5.5"}]}
            ],
            "readiness": {
              "configured": false,
              "ready": false,
              "status": "not_configured",
              "detail": "no llm.provider and llm.model configured"
            }
          },
          "autofill": {
            "configured": true,
            "ready": true,
            "status": "ready",
            "provider": "claude-code",
            "model": "claude-sonnet-5-5",
            "source": "cli",
            "detail": "uses your local CLI login"
          }
        }
        """#
        let c = try JSONDecoder().decode(ModelChoices.self, from: Data(json.utf8))
        XCTAssertEqual(c.decision.readiness?.configured, true)
        XCTAssertEqual(c.decision.readiness?.ready, false)
        XCTAssertEqual(c.decision.readiness?.status, "key_missing")
        XCTAssertEqual(c.decision.readiness?.keyEnvs, ["OPENROUTER_API_KEY"])
        XCTAssertEqual(c.decision.readiness?.keychainService, Keychain.openRouterService)
        XCTAssertEqual(c.llm.readiness?.configured, false)
        XCTAssertEqual(c.llm.readiness?.status, "not_configured")
        XCTAssertEqual(c.autofill?.ready, true)
        XCTAssertEqual(c.autofill?.provider, "claude-code")
        XCTAssertEqual(c.autofill?.source, "cli")
    }

    func testSelectionArguments() {
        XCTAssertEqual(ModelSelection(decisionProvider: "subq").arguments, ["config", "models", "--set", "--decision", "subq"])
        XCTAssertEqual(ModelSelection(llmProvider: "gemini", model: "gemini-4-hydrogen", triageModel: "gemini-4-hydrogen").arguments,
                       ["config", "models", "--set", "--llm", "gemini", "--model", "gemini-4-hydrogen"])
        XCTAssertEqual(ModelSelection(decisionProvider: "gemini", llmProvider: "anthropic", model: "claude-opus-5-5", triageModel: "claude-sonnet-5-5").arguments,
                       ["config", "models", "--set", "--decision", "gemini", "--llm", "anthropic", "--model", "claude-opus-5-5", "--triage-model", "claude-sonnet-5-5"])
        XCTAssertEqual(ModelSelection(workflows: [
            WorkflowSelection(workflow: "autofill_decision", provider: "subq"),
            WorkflowSelection(workflow: "resume", provider: "anthropic", model: "claude-opus-5-5"),
            WorkflowSelection(workflow: "draft", clear: true),
        ]).arguments, [
            "config", "models", "--set",
            "--workflow", "autofill_decision=subq",
            "--workflow", "resume=anthropic:claude-opus-5-5",
            "--workflow", "draft=default",
        ])
        XCTAssertThrowsError(try ModelSwitchClient(vaniBinary: vani).save(ModelSelection()), "an empty selection is not sent")
    }

    func testCustomModelPricingAndProviderArguments() throws {
        let sel = ModelSelection(
            llmProvider: "openrouter",
            model: "anthropic/claude-sonnet-4",
            triageModel: "google/gemini-2.5-flash",
            inputNanoUSD: 3000,
            outputNanoUSD: 15000
        )
        XCTAssertEqual(sel.arguments, [
            "config", "models", "--set",
            "--llm", "openrouter",
            "--model", "anthropic/claude-sonnet-4",
            "--triage-model", "google/gemini-2.5-flash",
            "--input-price", "3000",
            "--output-price", "15000",
        ])

        let spec = CustomProviderSpec(
            id: "my-gateway",
            type: "openai_compat",
            label: "My Gateway",
            baseURL: "https://gateway.example.com/v1",
            keyEnv: "MY_GATEWAY_API_KEY",
            keychainService: "my-gateway-api-key",
            defaultModel: "custom/model-v1",
            inputNanoUSD: 1200,
            outputNanoUSD: 6000
        )
        XCTAssertEqual(spec.arguments, [
            "config", "models", "--add-provider", "my-gateway",
            "--provider-type", "openai_compat",
            "--provider-label", "My Gateway",
            "--base-url", "https://gateway.example.com/v1",
            "--key-env", "MY_GATEWAY_API_KEY",
            "--keychain-service", "my-gateway-api-key",
            "--default-model", "custom/model-v1",
            "--input-price", "1200",
            "--output-price", "6000",
        ])

        let extendedJSON = #"""
        {"decision":{"provider":"openrouter","model":"liquid/d1.3-ultra","choices":[]},"llm":{"provider":"gemini","model":"gemini-4-hydrogen","triage_model":"gemini-3.8-flash","input_nano_usd_per_token":1500,"output_nano_usd_per_token":7500,"choices":[{"id":"gemini","label":"Google AI Studio","type":"gemini","keychain_service":"gemini-api-key","key_envs":["GEMINI_API_KEY","GOOGLE_API_KEY"],"default_model":"gemini-4-hydrogen","default_triage_model":"gemini-3.8-flash","input_nano_usd_per_token":1500,"output_nano_usd_per_token":7500,"models":[{"id":"gemini-4-hydrogen","label":"Gemini 4 Hydrogen"},{"id":"gemini-3.8-flash","label":"Gemini 3.8 Flash"}]},{"id":"my-gateway","label":"My Gateway","type":"openai_compat","base_url":"https://gateway.example.com/v1","keychain_service":"my-gateway-api-key","key_envs":["MY_GATEWAY_API_KEY"],"custom":true,"models":[]}]}}
        """#
        let decoded = try JSONDecoder().decode(ModelChoices.self, from: Data(extendedJSON.utf8))
        XCTAssertEqual(decoded.llm.choices[0].suggestedTriageModel(for: "gemini-4-hydrogen"), "gemini-3.8-flash")
        XCTAssertEqual(decoded.llm.choices[1].baseURL, "https://gateway.example.com/v1")
        XCTAssertTrue(decoded.llm.choices[1].custom)
        XCTAssertTrue(Keychain.isAllowedModelKeyService("my-gateway-api-key"))
        XCTAssertFalse(Keychain.isAllowedModelKeyService(Keychain.anthropicService))
        XCTAssertFalse(Keychain.isAllowedModelKeyService("anything-else"))
    }

    func testDecodesWorkflowsAndIncludesWorkflowLabelsInKeyItems() throws {
        let json = #"""
        {"decision":{"provider":"openrouter","model":"liquid/d1.2-ultra","choices":[{"id":"openrouter","label":"Liquid (OpenRouter)","model":"liquid/d1.2-ultra","host":"openrouter.ai","keychain_service":"openrouter-api-key","key_envs":["OPENROUTER_API_KEY"]},{"id":"subq","label":"SubQ Snap","model":"subq-snap-1.2","host":"api.subq.ai","keychain_service":"subq-api-key","key_envs":["SUBQ_API_KEY"]},{"id":"gemini","label":"Gemini Decision (AI Studio)","model":"gemini-decision-1","host":"generativelanguage.googleapis.com","keychain_service":"gemini-api-key","key_envs":["GEMINI_API_KEY","GOOGLE_API_KEY"]}]},"llm":{"provider":"gemini","model":"gemini-4-hydrogen","triage_model":"gemini-4-hydrogen","choices":[{"id":"anthropic","label":"Claude (Manvi)","models":[{"id":"claude-opus-5-5","label":"Claude Opus 5.5","input_nano_usd_per_token":4000,"output_nano_usd_per_token":20000}]},{"id":"gemini","label":"Google AI Studio","keychain_service":"gemini-api-key","key_envs":["GEMINI_API_KEY","GOOGLE_API_KEY"],"models":[{"id":"gemini-4-hydrogen","label":"Gemini 4 Hydrogen","input_nano_usd_per_token":1500,"output_nano_usd_per_token":7500}]}]},"workflows":[{"workflow":"autofill_decision","label":"Autofill decision","class":"decision","primary":true,"provider":"subq","model":"subq-snap-1.2","backend_kind":"decision","source":"workflows.autofill_decision","overridden":true,"key_env":"SUBQ_API_KEY","keychain_service":"subq-api-key","choices":[{"provider":"subq","label":"SubQ Snap","default_model":"subq-snap-1.2","keychain_service":"subq-api-key"}]},{"workflow":"resume","label":"Resume tailoring","class":"llm","provider":"anthropic","model":"claude-opus-5-5","source":"workflows.resume","overridden":true,"choices":[{"provider":"anthropic","label":"Claude (Manvi)","models":["claude-opus-5-5"]}]}]}
        """#
        let c = try JSONDecoder().decode(ModelChoices.self, from: Data(json.utf8))
        XCTAssertEqual(c.workflows.count, 2)
        XCTAssertEqual(c.workflows[0].workflow, "autofill_decision")
        XCTAssertTrue(c.workflows[0].primary)
        XCTAssertTrue(c.workflows[0].overridden)
        XCTAssertFalse(c.workflows[1].primary)
        XCTAssertEqual(c.workflows[0].choices.first?.defaultModel, "subq-snap-1.2")
        let subqItem = try XCTUnwrap(c.keyItems.first { $0.service == Keychain.subqService })
        XCTAssertTrue(subqItem.usedBy.contains("Autofill decision"), "workflow label should appear in key item usedBy")
    }

    // MARK: pasted keys

    func testPastedKeyValidation() throws {
        XCTAssertEqual(try Keychain.validatedModelKey("  sk-or-v1-abc\n"), "sk-or-v1-abc")
        for bad in ["", "   ", "sk a", "sk\nsecond", "sk\u{00A0}x", "ключ", String(repeating: "k", count: Keychain.maxModelKeyBytes + 1)] {
            XCTAssertThrowsError(try Keychain.validatedModelKey(bad)) { err in
                if bad.count > 3 { XCTAssertFalse(String(describing: err).contains(bad), "an error repeats the key") }
            }
        }
        let maxValid = String(repeating: "a", count: Keychain.maxModelServiceBytes - "-api-key".utf8.count) + "-api-key"
        let oversized = String(repeating: "a", count: Keychain.maxModelServiceBytes - "-api-key".utf8.count + 1) + "-api-key"
        for good in [Keychain.openRouterService, Keychain.subqService, Keychain.geminiService,
                     Keychain.anthropicService, "custom-provider-api-key", "my-provider-2-api-key", maxValid] {
            XCTAssertTrue(Keychain.isValidModelService(good), good)
            var savedService: String?
            try Keychain.setModelKey("sk-x", service: good, account: "owner",
                                     update: { _, _ in errSecItemNotFound },
                                     add: { item in savedService = item[kSecAttrService as String] as? String; return errSecSuccess })
            XCTAssertEqual(savedService, good)
            var removedService: String?
            try Keychain.removeModelKey(service: good, account: "owner",
                                        delete: { match in removedService = match[kSecAttrService as String] as? String; return errSecSuccess })
            XCTAssertEqual(removedService, good)
            // Public entry point accepts the service name and reaches key validation without touching Keychain.
            XCTAssertThrowsError(try Keychain.setModelKey("", service: good)) { err in
                XCTAssertTrue(String(describing: err).contains("empty"), "\(good): \(err)")
            }
        }
        // Invalid service names are rejected before reaching the Keychain.
        for bad in ["", "anything-else", "-api-key", "-leading-api-key", "trailing--api-key",
                    "empty--segment-api-key", "Gemini-api-key", "subq-api-key ", " subq-api-key",
                    "foo/bar-api-key", "foo\\bar-api-key", "café-api-key", oversized] {
            XCTAssertFalse(Keychain.isValidModelService(bad), bad)
            XCTAssertThrowsError(try Keychain.setModelKey("sk-x", service: bad))
            XCTAssertThrowsError(try Keychain.removeModelKey(service: bad))
        }
    }

    // MARK: the key a launch carries

    func testDecisionKeyRouteFollowsTheConfiguredProvider() throws {
        let fake = try fakeConfigModelsVani(self)
        XCTAssertThrowsError(try ModelSwitchClient(vaniBinary: fake, configPath: "/nonexistent/vani/config.json").load())
        XCTAssertEqual(ModelSwitchClient.fallbackDecisionKeyRoute,
                       ModelKeyRoute(service: Keychain.openRouterService, envVar: "OPENROUTER_API_KEY"))
        XCTAssertEqual(try ModelSwitchClient(vaniBinary: fake, configPath: try config(#"{"decide":{"openrouter_model":"liquid/d1.2-ultra"}}"#)).load().decisionKeyRoute.envVar,
                       "OPENROUTER_API_KEY")
        XCTAssertEqual(try ModelSwitchClient(vaniBinary: fake, configPath: try config(#"{"decide":{"provider":"subq"}}"#)).load().decisionKeyRoute,
                       ModelKeyRoute(service: Keychain.subqService, envVar: "SUBQ_API_KEY"))
        XCTAssertEqual(try ModelSwitchClient(vaniBinary: fake, configPath: try config(#"{"decide":{"provider":"gemini"}}"#)).load().decisionKeyRoute,
                       .aiStudio)
        XCTAssertThrowsError(try ModelSwitchClient(vaniBinary: fake, configPath: try config("not json")).load())
    }

    func testMalformedOrFailingConfigModelsFallsBackSafely() throws {
        let dir = try tempDir(self)
        let badJSON = dir.appendingPathComponent("vani-bad-json")
        try Data("#!/bin/sh\necho 'not-json'\nexit 0\n".utf8).write(to: badJSON)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: badJSON.path)

        let failing = dir.appendingPathComponent("vani-fail")
        try Data("#!/bin/sh\necho 'boom' >&2\nexit 2\n".utf8).write(to: failing)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: failing.path)

        let slow = dir.appendingPathComponent("vani-slow")
        try Data("#!/bin/sh\nexec sleep 5\n".utf8).write(to: slow)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: slow.path)

        let missing = URL(fileURLWithPath: "/nonexistent/vani")
        for bin in [badJSON, failing, missing] {
            XCTAssertThrowsError(try ModelSwitchClient(vaniBinary: bin).load(), bin.lastPathComponent)
            let r = DraftRunner(vaniBinary: bin, keys: .noKey, key: { nil }, decisionKey: { ModelSwitchTests.sentinel })
            guard case let .launch(l) = r.prepare(["run-once"], withDecisionKey: true) else {
                return XCTFail("fallback launch refused for \(bin.lastPathComponent)")
            }
            XCTAssertEqual(l.environment["OPENROUTER_API_KEY"], sentinel)
            XCTAssertEqual(l.decisionKey, .present)
        }
        XCTAssertThrowsError(try ModelSwitchClient(vaniBinary: slow, timeout: 0.3).load())
    }

    func testASubQLaunchCarriesTheSubQKeyOnly() throws {
        let fake = try fakeConfigModelsVani(self)
        let path = try config(#"{"decide":{"provider":"subq"},"llm":{"provider":"anthropic","model":"claude-opus-5-5"}}"#)
        let r = DraftRunner(vaniBinary: fake, configPath: path, keys: .noKey, key: { nil }, decisionKey: { ModelSwitchTests.sentinel })
        guard case let .launch(l) = r.prepare(["run-once"], withDecisionKey: true) else { return XCTFail("refused") }
        XCTAssertEqual(l.environment["SUBQ_API_KEY"], sentinel)
        XCTAssertNil(l.environment["OPENROUTER_API_KEY"])
        XCTAssertEqual(l.environment["VANI_NO_KEYCHAIN"], "1")
        XCTAssertEqual(l.decisionKey, .present)
    }

    func testAGeminiLLMLaunchCarriesTheAIStudioKey() throws {
        let fake = try fakeConfigModelsVani(self)
        let path = try config(#"{"llm":{"provider":"gemini","model":"gemini-4-hydrogen"},"decide":{"provider":"gemini"}}"#)
        final class Reads: @unchecked Sendable {
            private let lock = NSLock()
            private var n = 0
            func hit() { lock.lock(); n += 1; lock.unlock() }
            var count: Int { lock.lock(); defer { lock.unlock() }; return n }
        }
        let reads = Reads()
        let r = DraftRunner(vaniBinary: fake, configPath: path, keys: .anthropicAccount(nil), key: { nil },
                            decisionKey: { XCTFail("the decision model shares the AI Studio key just read"); return nil },
                            aiStudioKey: { reads.hit(); return ModelSwitchTests.sentinel })
        guard case let .launch(l) = r.prepare(["run-once"], withDecisionKey: true) else { return XCTFail("refused") }
        XCTAssertEqual(l.program, fake, "a gemini config starts vani itself, not anthropic-account")
        XCTAssertEqual(l.environment["GEMINI_API_KEY"], sentinel)
        XCTAssertEqual(l.environment["VANI_NO_KEYCHAIN"], "1")
        XCTAssertEqual(l.decisionKey, .present)
        XCTAssertEqual(reads.count, 1)
    }

    func testAGeminiLLMLaunchWithoutAKeyIsRefusedWithTheFix() throws {
        let fake = try fakeConfigModelsVani(self)
        let path = try config(#"{"llm":{"provider":"gemini","model":"gemini-4-hydrogen"}}"#)
        for lookup in [{ nil }, { "  " }] as [KeyLookup] {
            let r = DraftRunner(vaniBinary: fake, configPath: path, keys: .anthropicAccount(nil), key: { nil },
                                decisionKey: { nil }, aiStudioKey: lookup)
            guard case let .refused(reply) = r.prepare(["draft"]) else { return XCTFail("launched keyless") }
            XCTAssertEqual(reply.code, "keychain")
            XCTAssertTrue(reply.error?.contains(Keychain.geminiService) == true, reply.error ?? "")
            XCTAssertTrue(reply.error?.contains("Settings") == true)
        }
        // A job that calls no model never reads it.
        let r = DraftRunner(vaniBinary: fake, configPath: path, keys: .anthropicAccount(nil), key: { nil },
                            decisionKey: { nil }, aiStudioKey: { XCTFail("read for a modelless job"); return nil })
        guard case .launch = r.prepare(["jobs"], usesModel: false) else { return XCTFail("refused") }
        // The host's --no-keychain reads no Keychain item for the llm.
        let host = DraftRunner(vaniBinary: fake, configPath: path, keys: .noKey, key: { nil },
                               decisionKey: { nil }, aiStudioKey: { XCTFail("read under --no-keychain"); return nil })
        guard case .launch = host.prepare(["draft"]) else { return XCTFail("refused") }
    }

    // MARK: status labels

    func testBackendKindLabels() throws {
        func label(_ kind: String) throws -> String {
            let json = #"{"ok":true,"name":"n","kind":"\#(kind)","cap_usd":1,"spent_usd":0,"remaining_usd":1}"#
            return try JSONDecoder().decode(PipelineStatus.Backend.self, from: Data(json.utf8)).kindLabel
        }
        XCTAssertEqual(try label("llm"), "LLM")
        XCTAssertEqual(try label("openrouter"), "OpenRouter")
        XCTAssertEqual(try label("openrouter_notes"), "OpenRouter notes")
        XCTAssertEqual(try label("subq"), "SubQ")
        XCTAssertEqual(try label("gemini_notes"), "Gemini Decision notes")
        XCTAssertEqual(try label("future"), "future", "an unknown kind is never named as another provider")
    }
}
