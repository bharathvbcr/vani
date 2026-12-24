import AppKit
import Foundation
import Observation
import SafariServices
import ServiceManagement
import VaniApplyKit

/// The app's view of the shared bank. Every change goes through BankStore
/// (validated, locked, revisioned), the same path the browser extensions use;
/// the app re-reads when another process writes.
@MainActor
@Observable
final class AppModel {
    static let safariExtensionID = "dev.vbcr.vani.apply.extension"

    private(set) var store: BankStore?
    private(set) var snapshot = Snapshot(rev: 0, bank: .empty) {
        didSet { bankBytesCache = nil }
    }
    private(set) var activity: [ActivityEntry] = []
    /// A problem reading the store (corrupt file, container unavailable). Edits are blocked while set.
    /// Its `technicalDetail` keeps the raw failure, bounded, for the store banner's Details.
    private(set) var storeFailure: UserFacingError?
    /// The plain-language message of `storeFailure`.
    var storeError: String? { storeFailure?.message }
    /// The last failed action, shown through `FeedbackCoordinator`'s alert queue.
    var actionError: String? {
        didSet {
            // An unchanged value (reload() re-setting the same draft settings problem) raises nothing.
            guard actionError != oldValue, !suppressingActionErrorForward, let msg = actionError else { return }
            let captured = msg
            feedback?.presentError(
                UserFacingError(message: captured),
                onDismiss: { [weak self] in
                    if self?.actionError == captured { self?.actionError = nil }
                }
            )
        }
    }
    var notice: String? {
        didSet {
            guard notice != oldValue, let msg = notice else { return }
            let captured = msg
            feedback?.presentNotice(
                captured,
                onDismiss: { [weak self] in
                    if self?.notice == captured { self?.notice = nil }
                }
            )
        }
    }
    /// Main-window feedback coordinator for routing save errors, alerts, and notices.
    @ObservationIgnored var feedback: FeedbackCoordinator? {
        didSet {
            guard let feedback, oldValue !== feedback else { return }
            if let msg = actionError {
                let captured = msg
                feedback.presentError(
                    UserFacingError(message: captured),
                    onDismiss: { [weak self] in
                        if self?.actionError == captured { self?.actionError = nil }
                    }
                )
            }
            if let msg = notice {
                let captured = msg
                feedback.presentNotice(
                    captured,
                    onDismiss: { [weak self] in
                        if self?.notice == captured { self?.notice = nil }
                    }
                )
            }
        }
    }
    @ObservationIgnored private var suppressingActionErrorForward = false
    /// True when `bank.pre-import.json` is available in the store folder for one-click restore.
    private(set) var hasPreImportBackup = false
    /// The sidebar's selection: Home at launch; a notification click sets it to
    /// Jobs.
    var pane: Pane? = .home
    /// Guided first-run setup sheet (OnboardingWizardSheet): dismissible and resumable.
    var showOnboardingWizard = false
    var onboardingStep: Int = UserDefaults.standard.integer(forKey: "onboarding.wizardStep") {
        didSet { UserDefaults.standard.set(onboardingStep, forKey: "onboarding.wizardStep") }
    }

    func openOnboardingWizard(step: Int? = nil) {
        if let step { onboardingStep = step }
        showOnboardingWizard = true
    }

    private(set) var safariEnabled: Bool?
    private(set) var safariStateError: String?
    private(set) var chromeStatus: [ChromeConnector.Browser: ChromeConnector.Status] = [:]

    var extensionID: String {
        didSet { UserDefaults.standard.set(extensionID, forKey: "chromeExtensionID"); refreshChrome() }
    }

    var allowUnpackedChromeExtension: Bool {
        didSet { UserDefaults.standard.set(allowUnpackedChromeExtension, forKey: "allowUnpackedChromeExtension"); refreshChrome() }
    }

    private var timer: Timer?
    private var activationObserver: NSObjectProtocol?

    /// The three things a tick or a body evaluation would otherwise do again and again, as
    /// seams a test can count.
    private let readBank: @Sendable (BankStore) throws -> Snapshot
    private let readActivity: @Sendable (BankStore) throws -> [ActivityEntry]
    private let loadDraftSettings: @Sendable (URL) throws -> DraftSettings
    private let measureBank: @Sendable (Bank) -> Int

    init(store: BankStore? = nil, autoRegisterAgent: Bool = true, autoStartTimer: Bool = true,
         readBank: @escaping @Sendable (BankStore) throws -> Snapshot = { try $0.read() },
         readActivity: @escaping @Sendable (BankStore) throws -> [ActivityEntry] = { try $0.recentActivity() },
         loadDraftSettings: @escaping @Sendable (URL) throws -> DraftSettings = { try DraftSettings.load(from: $0) },
         measureBank: @escaping @Sendable (Bank) -> Int = { (try? $0.encoded().count) ?? 0 }) {
        self.readBank = readBank
        self.readActivity = readActivity
        self.loadDraftSettings = loadDraftSettings
        self.measureBank = measureBank
        extensionID = UserDefaults.standard.string(forKey: "chromeExtensionID") ?? ChromeConnector.defaultExtensionID
        allowUnpackedChromeExtension = UserDefaults.standard.bool(forKey: "allowUnpackedChromeExtension")
        if let store {
            self.store = store
        } else {
            do { self.store = try BankStore.shared() } catch { storeFailure = Self.storeFailure(for: error) }
        }
        reload()
        refreshChrome()
        refreshSafari()
        agentLeftAlone = !autoRegisterAgent
        // Shown as a set up Mac shows it; a demo asks ServiceManagement nothing (every call below is behind agentLeftAlone).
        if DemoMode.root != nil { agentLeftAlone = true; agentStatus = .enabled; scheduleCopy = .ready }
        if autoRegisterAgent {
            registerAgent()
        }
        // Re-read when a browser writes: a stat of bank.json every tick, the read itself (off the
        // main actor) only when that stamp moved.
        if autoStartTimer {
            timer = Timer.scheduledTimer(withTimeInterval: 2, repeats: true) { [weak self] _ in
                Task { @MainActor in await self?.reloadIfChanged() }
            }
            // The draft settings file is edited by hand too: read it again when the app comes forward.
            activationObserver = NotificationCenter.default.addObserver(
                forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main
            ) { [weak self] _ in
                // The owner may have approved (or switched off) the schedule agent in System Settings.
                MainActor.assumeIsolated { self?.refreshDraftSettings(); self?.refreshSchedule() }
            }
        }
    }

    var answers: [Answer] { snapshot.bank.answers.values.sorted { $0.key < $1.key } }
    var settings: Settings { snapshot.bank.settings }

    /// The size of the stored bank, encoded once per snapshot rather than once per body evaluation.
    @ObservationIgnored private var bankBytesCache: Int?
    var bankBytes: Int {
        if let bankBytesCache { return bankBytesCache }
        let size = measureBank(snapshot.bank)
        bankBytesCache = size
        return size
    }

    /// A demo bundle has no host in it. Its Chrome file, in the demo's own home, names the demo's vani, which is there.
    var hostBinary: URL { DemoMode.root?.vani ?? Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/vani-apply-host") }
    var vaniBinary: URL { DemoMode.root?.vani ?? Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/vani") }

    /// `vani jobs` for the Jobs tab, with the same Vani config and state folder as drafting.
    /// It reads no key: listing and marking spend nothing. Its views go to the app's one
    /// resident `vani jobs serve` (JobsServeClient), which falls back to the command.
    var jobsClient: JobsClient { draftSettings.jobsClient(vaniBinary: vaniBinary, resident: true) }

    /// `vani config target-summary`, used by OnboardingWizardSheet. It writes the configured config, so it reads the
    /// saved settings now and refuses every call when they cannot be read, as `draftRunner` does: the displayed
    /// `draftSettings` are defaults then, and a write through them would land in the default config.
    var targetSummaryClient: TargetSummaryClient {
        switch settingsForWrite() {
        case let .success(s): return s.targetSummaryClient(vaniBinary: vaniBinary)
        case let .failure(error): return TargetSummaryClient(vaniBinary: vaniBinary, refusal: String(describing: error))
        }
    }

    /// The Jobs client for the wizard's board add and remove, which write the configured config: throws, with the
    /// reason, when the saved settings cannot be read, so no board lands in the default config.
    func boardWriteClient() throws -> JobsClient {
        try settingsForWrite().get().jobsClient(vaniBinary: vaniBinary, resident: true)
    }

    /// The saved draft settings read from disk now (a missing file is the defaults), for a client that writes.
    private func settingsForWrite() -> Result<DraftSettings, Error> {
        guard let dir = store?.directory else { return .success(DraftSettings()) }
        let load = loadDraftSettings
        return Result { try load(dir) }
    }

    /// `vani audit` for the Audit tab: the weekly blind draw and its answers. It reads no key.
    var auditClient: AuditClient { AuditClient(jobs: jobsClient) }

    /// `vani status --json` for the Pipeline tab: local files only, no key.
    var pipelineClient: PipelineClient {
        let s = draftSettings
        return PipelineClient(vaniBinary: vaniBinary,
                              configPath: s.vaniConfig.isEmpty ? nil : s.vaniConfig,
                              stateDir: s.vaniStateDir.isEmpty ? nil : s.vaniStateDir)
    }

    /// `vani run-once` for the Pipeline tab's Run Now: the pipeline calls
    /// decision models, so it gets the keys drafting gets.
    var manualRunLauncher: ManualRunLauncher {
        ManualRunLauncher(runner: draftRunner)
    }

    /// `vani jobs retriage` for the Jobs tab's "Re-triage with Sonnet": it asks a model, so it runs
    /// through the draft runner and gets the keys drafting gets (never read here: on the anthropic
    /// path `anthropic-account` adds them). Its estimate and clear start `vani` with no key.
    var retriageClient: RetriageClient {
        RetriageClient(runner: draftRunner)
    }

    /// `vani jobs resume` for the Jobs tab's Resume card: a build asks Opus, so it runs through the draft
    /// runner and gets the keys drafting gets (never read here: on the anthropic path `anthropic-account`
    /// adds them). Show, use, revalidate and render start `vani` with no key; each call has its own timeout.
    var resumeStudioClient: ResumeStudioClient {
        ResumeStudioClient(runner: draftRunner)
    }

    /// `vani doctor` for the Pipeline tab's doctor: a review asks Opus, so it runs through the draft
    /// runner like a re-triage. Its estimate and `--last` start `vani` with no key.
    var doctorClient: DoctorClient {
        DoctorClient(runner: draftRunner)
    }

    /// `vani jobs cover` for the Resume card's letter. Build spends the draft budget. Use does not.
    var coverClient: CoverLetterClient {
        CoverLetterClient(runner: draftRunner)
    }

    // MARK: - Agent

    /// The login-item agent that runs drafts and suggestions for both browsers.
    private let agentService = SMAppService.agent(plistName: AgentConstants.plistName)
    private(set) var agentStatus: SMAppService.Status = .notRegistered
    private(set) var agentError: String?
    /// This copy was launched with -VaniApplyNoAgent YES (a screenshot or fixture
    /// rig): it never registers the agent, which stays with the copy that owns it.
    private(set) var agentLeftAlone = false

    /// Register the agent, and repair a stale registration. macOS may ask for
    /// approval in Login Items. Replacing the app bundle (every rebuild) makes
    /// launchd's copy of the job stale while SMAppService still says .enabled,
    /// so an enabled agent that does not answer is unregistered and registered
    /// again. So is one that answers from another copy of the app (the job is
    /// one per user, and the last copy to register owns it): it would run that
    /// copy's `vani` for both browsers. `repair` forces it (Settings > Register again).
    func registerAgent(repair: Bool = false) {
        guard External.mayPresent("register agent") else { return }
        guard !agentLeftAlone else {
            notice = "This copy of Vani Apply was launched with \(AgentLaunch.argument) YES, so it leaves the login agent alone. Relaunch it without that argument to register the agent here."
            return
        }
        agentError = nil
        let own = Bundle.main.bundleURL
        Task {
            // The two blocking halves (an XPC round trip each) run off the main actor and off the
            // cooperative pool; the unregister between them is a real async call.
            // Each has its own SMAppService handle: it is not Sendable across actors.
            let stale = await BlockingWork.value { () -> Bool in
                let service = SMAppService.agent(plistName: AgentConstants.plistName)
                return service.status == .enabled
                    && AgentIdentity.reregister(repair: repair, agentBundle: XPCAgentClient().identity(), ownBundle: own) != nil
            }
            var failure: String?
            if stale {
                do { try await agentService.unregister() } catch { failure = error.localizedDescription }
            }
            if failure == nil {
                failure = await BlockingWork.value { () -> String? in
                    let service = SMAppService.agent(plistName: AgentConstants.plistName)
                    do {
                        if service.status != .enabled { try service.register() }
                        // Ask again: a copy that still answers from elsewhere is reported, not taken for this app's.
                        if service.status == .enabled, let theirs = XPCAgentClient().identity(),
                           case let .foreign(path)? = AgentIdentity.reregister(repair: false, agentBundle: theirs, ownBundle: own) {
                            return "it runs from another copy of Vani Apply (\(path)). Quit that copy, then choose Register again."
                        }
                        return nil
                    } catch {
                        return error.localizedDescription
                    }
                }
            }
            agentError = failure
            agentStatus = agentService.status
        }
    }

    func openLoginItems() {
        guard External.mayPresent("Login Items") else { return }
        SMAppService.openSystemSettingsLoginItems()
    }

    var agentSummary: String {
        if agentLeftAlone, DemoMode.root == nil {
            return "Left alone on purpose: this copy was launched with \(AgentLaunch.argument) YES, so Safari and Chrome use whichever copy of Vani Apply registered the agent."
        }
        switch agentStatus {
        case .enabled:
            if let agentError, !agentError.isEmpty {
                return "Registered, but \(BoundedText.sentence(agentError))"
            }
            return ChromeConnector.isSupported
                ? "Running on demand: Safari and Chrome can ask for drafts and suggestions."
                : "Running on demand: Safari can ask for drafts and suggestions."
        case .requiresApproval: return "Waiting for approval in System Settings > General > Login Items."
        case .notFound:
            let relative = "Contents/Library/LaunchAgents/\(AgentConstants.plistName)"
            let inside: Bool
            if case .file = BundleMember.place(bundle: Bundle.main.bundleURL, relative: relative) { inside = true } else { inside = false }
            return AgentCopy.notFoundLine(error: agentError, plistInside: inside)
        case .notRegistered:
            guard let agentError, !agentError.isEmpty else { return "Not registered." }
            return "Not registered: \(BoundedText.sentence(agentError))"
        @unknown default: return "Unknown state."
        }
    }

    // MARK: - Schedule agent

    /// What macOS says about the schedule agent: the opt-in login item that keeps `vani daemon`
    /// running (ScheduleAgent.swift). It is never registered by launch, only by the Pipeline
    /// tab's "Run on schedule" switch. Read when the tab appears and after each change, since
    /// the owner can also switch it in System Settings.
    private(set) var scheduleStatus: ScheduleToggle.Registration = .notRegistered
    /// What this bundle can register. ServiceManagement's `.notFound` is also a
    /// never-registered agent, so the file decides whether the switch can turn it on.
    private(set) var scheduleCopy: ScheduleAgent.BundleCopy = .absent
    private(set) var scheduleError: String?
    private(set) var scheduleBusy = false
    /// Invalidates a status read that started before a register or unregister.
    private var scheduleEpoch = ScheduleToggle.Epoch()

    static func registration(_ status: SMAppService.Status) -> ScheduleToggle.Registration {
        switch status {
        case .enabled: .enabled
        case .requiresApproval: .requiresApproval
        case .notFound: .notFound
        case .notRegistered: .notRegistered
        @unknown default: .notRegistered
        }
    }

    /// Reads the registration. Reading registers nothing, but a rig that leaves the agents
    /// alone (and the tests) does not ask at all.
    func refreshSchedule() {
        guard !agentLeftAlone else { return }
        let token = scheduleEpoch.current
        Task {
            let status = await BlockingWork.value { SMAppService.agent(plistName: ScheduleAgentConstants.plistName).status }
            let copy = ScheduleAgent.inspect(bundle: Bundle.main.bundleURL)
            // A change that started after this read, or one still in flight, owns the screen.
            guard scheduleEpoch.isCurrent(token), !scheduleBusy else { return }
            // The file first: publishing `.notFound` while `scheduleCopy` is still `.absent`
            // would flash "this copy has no schedule agent" for a bundle that has one.
            scheduleCopy = copy
            scheduleStatus = Self.registration(status)
        }
    }

    /// The schedule switch as the Pipeline pane shows it. A demo's is an ordinary one that nothing stands behind: its
    /// agent is left alone like a second copy's, but saying so would film a fault, and the daemon follows the switch.
    func scheduleToggle(daemon: PipelineStatus.Daemon?, demo: Bool = DemoMode.root != nil) -> ScheduleToggle {
        ScheduleToggle.make(registration: scheduleStatus, error: scheduleError,
                            daemon: demo ? .init(running: scheduleStatus == .enabled) : daemon,
                            leftAlone: agentLeftAlone && !demo, copy: scheduleCopy)
    }

    /// Registers (macOS may then wait for approval in Login Items) or unregisters the schedule
    /// agent. Unregistering stops the helper, which ends the daemon first. `repair` registers
    /// again from scratch: a replaced app bundle leaves launchd's copy of the job stale.
    func setScheduleEnabled(_ on: Bool, repair: Bool = false, demo: Bool = DemoMode.root != nil) {
        if demo { scheduleStatus = on ? .enabled : .notRegistered; return }
        guard !agentLeftAlone, !scheduleBusy else { return }
        scheduleBusy = true
        scheduleError = nil
        // Drops a refresh that already read the old status.
        _ = scheduleEpoch.begin()
        let statusNow = scheduleStatus
        let bundle = Bundle.main.bundleURL
        Task {
            var failure: String?
            let copy = ScheduleAgent.inspect(bundle: bundle)
            if on, copy != .ready {
                // Do not ask ServiceManagement to register a plist that is missing or refused.
                let why: String? = { if case let .unusable(text) = copy { return text } else { return nil } }()
                self.publishSchedule(status: copy == .absent ? .notFound : statusNow, copy: copy, failure: why)
                return
            }
            do {
                try await Self.performSchedule(ScheduleToggle.order(on: on, repair: repair, status: statusNow))
            } catch let fault as ScheduleToggle.Fault {
                failure = fault.text
            } catch {
                failure = BoundedText.sentence(error.localizedDescription)
            }
            let status = await BlockingWork.value { SMAppService.agent(plistName: ScheduleAgentConstants.plistName).status }
            let after = ScheduleAgent.inspect(bundle: bundle)
            // A registration that now waits for approval is the expected result, not a failure.
            self.publishSchedule(status: Self.registration(status), copy: after, failure: status == .requiresApproval ? nil : failure)
        }
    }

    /// Publishes a schedule read only if no newer change has started. Clears the busy flag
    /// either way when this call was the one that set it: a dropped publish must not leave
    /// the switch stuck.
    private func publishSchedule(status: ScheduleToggle.Registration, copy: ScheduleAgent.BundleCopy, failure: String?) {
        let token = scheduleEpoch.begin()
        guard scheduleEpoch.isCurrent(token) else {
            scheduleBusy = false
            return
        }
        scheduleCopy = copy
        scheduleError = failure
        scheduleStatus = status
        scheduleBusy = false
    }

    /// Runs `order`. A missing job on unregister is success. A register that finds the agent
    /// already registered is unregistered and registered once more, and not again.
    private static func performSchedule(_ order: ScheduleToggle.Order) async throws {
        switch order {
        case .leave: return
        case .unregister:
            try await scheduleUnregister(missingOK: true)
        case .register:
            try await scheduleRegister(replaceIfPresent: true)
        case .replace:
            try await scheduleUnregister(missingOK: true)
            try await scheduleRegister(replaceIfPresent: false)
        }
    }

    private static func scheduleRegister(replaceIfPresent: Bool) async throws {
        do {
            try await scheduleRegisterCall()
        } catch ScheduleToggle.Fault.alreadyRegistered where replaceIfPresent {
            try await scheduleUnregister(missingOK: true)
            try await scheduleRegisterCall()
        }
    }

    private static func scheduleRegisterCall() async throws {
        let result = await BlockingWork.run {
            try SMAppService.agent(plistName: ScheduleAgentConstants.plistName).register()
        }
        if case let .failure(error) = result { throw ScheduleToggle.Fault.classify(error as NSError) }
    }

    private static func scheduleUnregister(missingOK: Bool) async throws {
        do {
            try await SMAppService.agent(plistName: ScheduleAgentConstants.plistName).unregister()
        } catch {
            let fault = ScheduleToggle.Fault.classify(error as NSError)
            if missingOK, case .jobMissing = fault { return }
            throw fault
        }
    }

    func openScheduleLoginItems() { if External.mayPresent("Login Items") { SMAppService.openSystemSettingsLoginItems() } }

    // MARK: - Drafting

    /// Why the saved draft settings cannot be used, or nil when they load (a missing file is fine).
    /// As of the last `refreshDraftSettings()`.
    private(set) var draftSettingsProblem: String?

    /// The settings for display and for the local read-only clients. A corrupt file shows as
    /// defaults here, and `draftSettingsProblem` is what says so (Settings and reload() raise it).
    /// Anything that launches vani with a model or an account (drafts, Run Now) goes through
    /// `draftRunner`, which refuses instead. Read from disk by `refreshDraftSettings()` (at load,
    /// on a save, when the app comes forward, when Settings appears), not on every access: the
    /// views ask for it on every body evaluation.
    private(set) var draftSettings = DraftSettings()
    @ObservationIgnored private let activeBookmarkScopes = SecurityScopedBookmarks.ActiveScopes()

    func refreshDraftSettings() {
        guard let dir = store?.directory else {
            draftSettings = DraftSettings()
            draftSettingsProblem = nil
            activeBookmarkScopes.stopAll()
            return
        }
        do {
            let loaded = try loadDraftSettings(dir)
            draftSettings = loaded
            draftSettingsProblem = nil
            activeBookmarkScopes.replace(with: loaded.securityScopedBookmarks)
        } catch {
            draftSettings = DraftSettings()
            draftSettingsProblem = UserFacingErrorMapper.map(error).message
            activeBookmarkScopes.stopAll()
        }
    }

    /// The runner for the saved settings; it refuses every launch when the file is unreadable.
    var draftRunner: DraftRunner {
        guard let dir = store?.directory else { return DraftSettings().runner(vaniBinary: vaniBinary, jarvis: .absent) }
        return DraftSettings.runner(loadingFrom: dir, vaniBinary: vaniBinary)
    }

    func saveDraftSettings(_ s: DraftSettings) {
        guard let dir = store?.directory else {
            actionError = "Settings were not saved: " + (storeError ?? "Vani Apply's App Group folder is unavailable.")
            return
        }
        do { try s.save(to: dir) } catch {
            let mapped = UserFacingErrorMapper.map(error)
            var retry: (@MainActor () async -> Void)?
            if mapped.canRetry { retry = { [weak self] in self?.saveDraftSettings(s) } }
            presentActionError(mapped, onRetry: retry)
        }
        refreshDraftSettings()
    }

    /// The accounts the account picker offers, from `anthropic-account list
    /// --json` off the main thread, or why there are none (the launcher not
    /// installed, no ~/.anthropic-accounts yet). Reads no secret.
    func anthropicAccounts() async -> (names: [String], problem: String?) {
        if DemoMode.root != nil { return (["demo"], nil) }
        return await BlockingWork.value { () -> (names: [String], problem: String?) in
            guard let launcher = AnthropicAccount.locate() else {
                return ([], "anthropic-account is not installed in ~/.local/bin or /opt/homebrew/bin.")
            }
            do { return (try AnthropicAccount.list(launcher: launcher), nil) } catch {
                return ([], UserFacingErrorMapper.map(error).message)
            }
        }
    }

    /// Run one draft off the main thread. On the anthropic path the runner starts
    /// vani through anthropic-account, which reads the chosen account's key.
    func draft(_ request: DraftRequest) async -> DraftReply {
        let runner = draftRunner
        let reply = await BlockingWork.value { runner.run(request) }
        if let store {
            let entry = ActivityEntry(source: .app, event: .draft, counts: [reply.error == nil ? "drafted" : "failed": 1])
            await appendActivity(store, entry)
        }
        return reply
    }

    @discardableResult
    func saveDraft(question: String, text: String) async -> Bool {
        await change(.edit, counts: ["drafted": 1]) { bank in
            let a = try Editing.savingDraft(question: question, text: text, in: bank)
            bank.answers[a.key] = a
        }
    }
    var chromeExtensionFolder: URL { Bundle.main.bundleURL.appendingPathComponent("Contents/Resources/chrome-extension") }
    var connector: ChromeConnector { .forCurrentUser(hostBinary: hostBinary) }

    // MARK: - Reading

    /// The bank.json stamp the current snapshot was read under, taken before that read so a write
    /// landing during it shows up as a changed stamp on the next tick.
    private var bankStampSeen: BankStore.BankStamp?
    /// Bumped by every read or write made on the main actor, so a background read that started
    /// before one cannot overwrite what it produced.
    private var bankGeneration = 0
    private var tickReading = false

    /// A read the user asked for (launch, Retry, after moving a corrupt bank aside). It waits
    /// for the lock on the main actor, which is acceptable for a deliberate action; the timer
    /// goes through `reloadIfChanged()`.
    func reload() {
        guard let store else { return }
        bankGeneration += 1
        refreshDraftSettings()
        let stamp = store.bankStamp()
        do {
            snapshot = try readBank(store)
            bankStampSeen = stamp
            activityStamp = nil
            activity = []
            storeFailure = nil
            hasPreImportBackup = store.hasPreImportBackup()
            if let problem = draftSettingsProblem { actionError = problem }
            Task { await self.refreshActivity(store) }
        } catch {
            storeFailure = Self.storeFailure(for: error)
        }
    }

    /// One timer tick. A stat of bank.json says whether anything changed; only then is the bank
    /// read, off the main actor (the read waits up to the lock timeout and parses and validates
    /// the whole file), and the result applied here. While the store is in error the read is
    /// retried every tick, since a lock timeout clears without the file changing.
    func reloadIfChanged() async {
        guard let store, !tickReading else { return }
        let stamp = store.bankStamp()
        if stamp != bankStampSeen || storeError != nil {
            tickReading = true
            defer { tickReading = false }
            let generation = bankGeneration
            let read = readBank
            let result = await BlockingWork.run { try read(store) }
            guard generation == bankGeneration else { return } // a read or an edit here superseded this one
            switch result {
            case let .success(next):
                bankStampSeen = stamp
                if next.rev != snapshot.rev || storeError != nil {
                    snapshot = next
                    storeFailure = nil
                }
            case let .failure(error):
                storeFailure = Self.storeFailure(for: error)
            }
        }
        await refreshActivity(store)
    }

    /// The activity log as last read, by its files' stamp. Every tick used to
    /// re-read and re-decode up to 500 lines from both files and republish
    /// them, redrawing the Activity list, though nothing had been appended.
    private var activityStamp: BankStore.ActivityStamp?
    /// Bumped by Clear: an activity read that started before it is from before the clear and is not applied.
    private var activityEpoch = 0

    /// Re-read the log only when its files changed. The stamp is taken before
    /// the read, so an append landing in between is read again next tick
    /// rather than missed. The stat and the read wait off the main actor; a
    /// read that throws leaves the previous activity in place.
    private func refreshActivity(_ store: BankStore) async {
        let generation = bankGeneration
        let epoch = activityEpoch
        let previous = activityStamp
        let readActivity = readActivity
        let read = await BlockingWork.value { () -> (stamp: BankStore.ActivityStamp, entries: [ActivityEntry]?) in
            let stamp = store.activityStamp()
            guard stamp != previous else { return (stamp, nil) }
            return (stamp, try? readActivity(store))
        }
        guard generation == bankGeneration, epoch == activityEpoch else { return }
        guard read.stamp != activityStamp, let entries = read.entries else { return }
        activityStamp = read.stamp
        activity = entries
    }

    /// Append one log line and refresh, both off the main actor. A log that throws is skipped,
    /// the same as the edit path.
    private func appendActivity(_ store: BankStore, _ entry: ActivityEntry) async {
        await BlockingWork.value { try? store.log(entry) }
        await refreshActivity(store)
    }

    /// A store read failure for the banner: the mapper's plain message, and as technical detail the
    /// mapper's (bounded) detail, or the raw error text when the mapper kept none and its message is not
    /// already that text. So a failure worded generically ("Something went wrong") stays diagnosable.
    static func storeFailure(for error: Error) -> UserFacingError {
        let mapped = UserFacingErrorMapper.map(error)
        let raw = String(describing: error)
        return UserFacingError(
            message: mapped.message,
            technicalDetail: mapped.technicalDetail ?? (raw == mapped.message ? nil : raw),
            canRetry: mapped.canRetry,
            recoveryHint: mapped.recoveryHint
        )
    }

    // MARK: - Editing

    func presentActionError(
        _ error: UserFacingError,
        onRetry: (@MainActor () async -> Void)? = nil
    ) {
        let message = error.message
        suppressingActionErrorForward = true
        actionError = message
        suppressingActionErrorForward = false
        feedback?.presentError(
            error,
            onRetry: onRetry,
            onDismiss: { [weak self] in
                if self?.actionError == message { self?.actionError = nil }
            }
        )
    }

    private func reportActionError(
        _ error: UserFacingError,
        onRetry: (@MainActor () async -> Void)? = nil
    ) {
        if onRetry == nil, feedback?.reportError(error.message) == true {
            return
        }
        presentActionError(error, onRetry: onRetry)
    }

    private func reportActionError(_ message: String) {
        reportActionError(UserFacingError(message: message))
    }

    /// The bank write, its log line and the activity re-read take the bank lock off the main
    /// actor. The snapshot, activity, generation and action error are applied back here.
    private func change(_ event: ActivityEntry.Event, counts: [String: Int]? = nil, _ body: @escaping @Sendable (inout Bank) throws -> Void) async -> Bool {
        guard let store, storeError == nil else {
            reportActionError(storeError ?? "The answer bank is unavailable.")
            return false
        }
        let previous = activityStamp
        let epoch = activityEpoch
        let result = await BlockingWork.run { () throws -> (Snapshot, BankStore.ActivityStamp, [ActivityEntry]?) in
            let snap = try store.update(body)
            try? store.log(ActivityEntry(source: .app, event: event, counts: counts))
            let stamp = store.activityStamp()
            let entries: [ActivityEntry]? = stamp == previous ? nil : (try? store.recentActivity())
            return (snap, stamp, entries)
        }
        switch result {
        case let .success((snap, stamp, entries)):
            bankGeneration += 1
            if snap.rev >= snapshot.rev {
                snapshot = snap
                if stamp != activityStamp, epoch == activityEpoch, let entries {
                    activityStamp = stamp
                    activity = entries
                }
            }
            return true
        case let .failure(error):
            bankGeneration += 1
            reportActionError(UserFacingErrorMapper.map(error))
            return false
        }
    }

    @discardableResult
    func add(question: String, kind: FieldKind, text: String) async -> Bool {
        await change(.edit, counts: ["added": 1]) { bank in
            let a = try Editing.newAnswer(question: question, kind: kind, text: text, in: bank)
            bank.answers[a.key] = a
        }
    }

    @discardableResult
    func edit(key: String, text: String) async -> Bool {
        await change(.edit, counts: ["edited": 1]) { bank in
            guard let a = bank.answers[key] else { throw BankError("that answer was deleted elsewhere") }
            bank.answers[key] = try Editing.edited(a, text: text)
        }
    }

    /// Add `label` as another wording of the answer `key` (the duplicate an add would have hit).
    @discardableResult
    func addWording(_ label: String, to key: String) async -> Bool {
        await change(.edit, counts: ["wordings": 1]) { bank in
            bank.answers[key] = try Dedup.addingWording(label, to: key, in: bank)
        }
    }

    // MARK: - Duplicates

    /// `vani answers similar`, with Vani's config and state folder as drafting uses.
    var similarLabels: SimilarLabels {
        let s = draftSettings
        return SimilarLabels(vaniBinary: vaniBinary,
                             configPath: s.vaniConfig.isEmpty ? nil : s.vaniConfig,
                             stateDir: s.vaniStateDir.isEmpty ? nil : s.vaniStateDir)
    }

    /// Clusters from the bank as it is now, with any similar-wording pairs already found.
    func duplicateClusters(similar: SimilarResult? = nil) -> [Dedup.Cluster] {
        var pairs: [SimilarPair] = []
        if case let .available(found, _)? = similar { pairs = found }
        return Dedup.clusters(bank: snapshot.bank, similar: pairs)
    }

    /// The similar-wording pass, off the main thread. The child is bounded by SimilarLabels.timeout.
    func findSimilarWordings() async -> SimilarResult {
        let bank = snapshot.bank
        let client = similarLabels
        return await BlockingWork.value { client.find(in: bank) }
    }

    /// Merge the plans in one validated write (one revision). Counts only reach the log.
    @discardableResult
    func merge(_ plans: [Dedup.MergePlan]) async -> Bool {
        let removed = plans.reduce(0) { $0 + $1.merged.count }
        return await change(.edit, counts: ["merged": removed, "clusters": plans.count]) { bank in
            try Dedup.merge(bank: &bank, plans: plans)
        }
    }

    func delete(keys: Set<String>) async {
        _ = await change(.delete, counts: ["deleted": keys.count]) { bank in
            for k in keys { bank.answers.removeValue(forKey: k) }
        }
    }

    func setCaptureSelfId(_ on: Bool) async {
        _ = await change(.settings) { $0.settings.captureSelfId = on }
    }

    @discardableResult
    func disable(host input: String) async -> Bool {
        guard let host = Editing.hostname(input) else {
            actionError = "“\(input)” is not a hostname (for example jobs.lever.co)."
            return false
        }
        return await change(.settings) { bank in
            if !bank.settings.disabledHosts.contains(host) { bank.settings.disabledHosts.append(host) }
        }
    }

    @discardableResult
    func enable(host: String) async -> Bool {
        await change(.settings) { bank in
            bank.settings.disabledHosts.removeAll { $0 == host }
        }
    }

    struct PendingImport: Equatable, Sendable {
        let fileName: String
        let currentAnswerCount: Int
        let incomingAnswerCount: Int
        let droppedSecretCount: Int
        let baseRev: Int
        let bank: Bank
    }

    /// Read and validate an import file off the main actor without modifying the store.
    /// Returns nil and sets `actionError` when the file is unreadable, oversized, or invalid.
    func prepareImport(from url: URL) async -> PendingImport? {
        let currentCount = snapshot.bank.answers.count
        let baseRev = snapshot.rev
        let fileName = url.lastPathComponent
        let result = await BlockingWork.run { () throws -> BankValidator.Result in
            let scoped = url.startAccessingSecurityScopedResource()
            defer { if scoped { url.stopAccessingSecurityScopedResource() } }
            switch PathProbe.leaf(url) {
            case .regular(let bytes) where bytes > Int64(Limits.maxBankBytes):
                throw BankError("bank file is larger than \(Limits.maxBankBytes) bytes")
            case .notRegular:
                throw BankError("bank file is unreadable")
            case .regular, .absent, .danglingLink, .unavailable:
                break
            }
            let data = try Data(contentsOf: url)
            return try BankValidator.validate(json: data)
        }
        switch result {
        case let .success(checked):
            return PendingImport(
                fileName: fileName,
                currentAnswerCount: currentCount,
                incomingAnswerCount: checked.bank.answers.count,
                droppedSecretCount: checked.droppedSecret,
                baseRev: baseRev,
                bank: checked.bank
            )
        case let .failure(error):
            let mapped = UserFacingErrorMapper.map(error)
            presentActionError(UserFacingError(
                message: "Import refused: \(mapped.message)",
                technicalDetail: mapped.technicalDetail,
                canRetry: false,
                recoveryHint: mapped.recoveryHint
            ))
            return nil
        }
    }

    /// Commit a previously validated import: saves a pre-import backup copy in the store folder,
    /// replaces `bank.json` under the store lock with revision checking, and logs the import.
    @discardableResult
    func commitImport(_ pending: PendingImport) async -> Bool {
        guard let store, storeError == nil else {
            actionError = storeError ?? "The answer bank is unavailable."
            return false
        }
        let previous = activityStamp
        let epoch = activityEpoch
        let result = await BlockingWork.run { () throws -> (ReplaceResult, BankStore.ActivityStamp, [ActivityEntry]?) in
            let replaced = try store.replaceWithBackup(bank: pending.bank, baseRev: pending.baseRev)
            if case .stored = replaced {
                try? store.log(ActivityEntry(source: .app, event: .import, counts: [
                    "answers": pending.incomingAnswerCount,
                    "droppedSecret": pending.droppedSecretCount,
                ]))
            }
            let stamp = store.activityStamp()
            let entries: [ActivityEntry]? = stamp == previous ? nil : (try? store.recentActivity())
            return (replaced, stamp, entries)
        }
        switch result {
        case let .success((.stored(snap, _), stamp, entries)):
            bankGeneration += 1
            if snap.rev >= snapshot.rev {
                snapshot = snap
                if stamp != activityStamp, epoch == activityEpoch, let entries {
                    activityStamp = stamp
                    activity = entries
                }
            }
            hasPreImportBackup = true
            notice = "Imported \(pending.incomingAnswerCount) answers" + (pending.droppedSecretCount > 0 ? "; dropped \(pending.droppedSecretCount) secret-looking answers." : ".")
            return true
        case let .success((.conflict(current), _, _)):
            bankGeneration += 1
            if current.rev >= snapshot.rev {
                snapshot = current
            }
            actionError = "The answer bank changed in another browser while you were confirming. Import again to review the updated count."
            return false
        case let .failure(error):
            bankGeneration += 1
            let mapped = UserFacingErrorMapper.map(error)
            var retry: (@MainActor () async -> Void)?
            if mapped.canRetry { retry = { [weak self] in _ = await self?.commitImport(pending) } }
            presentActionError(mapped, onRetry: retry)
            return false
        }
    }

    /// Restore the answer bank saved immediately before the last import.
    @discardableResult
    func restorePreImportBackup() async -> Bool {
        guard let store, storeError == nil else {
            actionError = storeError ?? "The answer bank is unavailable."
            return false
        }
        let previous = activityStamp
        let epoch = activityEpoch
        let result = await BlockingWork.run { () throws -> (Snapshot, BankStore.ActivityStamp, [ActivityEntry]?, String?) in
            // A restore whose backup could not be removed afterwards restored the bank: it is reported, and
            // the backup is still offered (restoring it again is harmless).
            var leftover: String?
            let snap: Snapshot
            do {
                snap = try store.restorePreImportBackup()
            } catch let kept as BankStore.BackupNotRemoved {
                snap = kept.snapshot
                leftover = kept.description
            }
            try? store.log(ActivityEntry(source: .app, event: .import, counts: [
                "answers": snap.bank.answers.count,
                "restored": 1,
            ]))
            let stamp = store.activityStamp()
            let entries: [ActivityEntry]? = stamp == previous ? nil : (try? store.recentActivity())
            return (snap, stamp, entries, leftover)
        }
        switch result {
        case let .success((snap, stamp, entries, leftover)):
            bankGeneration += 1
            if snap.rev >= snapshot.rev {
                snapshot = snap
                if stamp != activityStamp, epoch == activityEpoch, let entries {
                    activityStamp = stamp
                    activity = entries
                }
            }
            let count = snap.bank.answers.count
            if let leftover {
                hasPreImportBackup = store.hasPreImportBackup()
                actionError = "Restored \(count) answer\(count == 1 ? "" : "s"), but \(leftover)."
                return true
            }
            hasPreImportBackup = false
            notice = "Restored \(count) answer\(count == 1 ? "" : "s") from the previous bank."
            return true
        case let .failure(error):
            bankGeneration += 1
            let mapped = UserFacingErrorMapper.map(error)
            var retry: (@MainActor () async -> Void)?
            if mapped.canRetry { retry = { [weak self] in _ = await self?.restorePreImportBackup() } }
            presentActionError(
                UserFacingError(
                    message: "Restore failed: \(mapped.message)",
                    technicalDetail: mapped.technicalDetail,
                    canRetry: mapped.canRetry,
                    recoveryHint: mapped.recoveryHint
                ),
                onRetry: retry
            )
            return false
        }
    }

    func importBank(from url: URL) async {
        guard let pending = await prepareImport(from: url) else { return }
        await commitImport(pending)
    }

    func exportData() -> Data? {
        do {
            let exported = (store != nil && ContactsMarker.exists(in: store!.directory)) ? snapshot.bank.omittingContactAnswers() : snapshot.bank
            let data = try Editing.exportData(exported)
            if let store {
                let entry = ActivityEntry(source: .app, event: .export, counts: ["answers": exported.answers.count])
                Task { await self.appendActivity(store, entry) }
            }
            return data
        } catch {
            let mapped = UserFacingErrorMapper.map(error)
            presentActionError(UserFacingError(
                message: "Export failed: \(mapped.message)",
                technicalDetail: mapped.technicalDetail,
                canRetry: mapped.canRetry,
                recoveryHint: mapped.recoveryHint
            ))
            return nil
        }
    }

    /// Export the answer bank to JSON. When `includeContacts` is true and contacts were migrated
    /// to Jarvis (`ContactsMarker`), fetches migrated contacts via the `contacts` op and merges
    /// them into the exported bank, returning a warning if Jarvis is unreachable.
    func exportData(includeContacts: Bool) async -> (data: Data, warning: String?)? {
        guard includeContacts, let store, ContactsMarker.exists(in: store.directory) else {
            guard let data = exportData() else { return nil }
            return (data, nil)
        }
        let dir = store.directory
        let runner = draftRunner
        // The contacts are Jarvis's now: a contact answer still in the bank (an older import) is stale, so only what
        // Jarvis returns is exported, and an unavailable contact is left out rather than filled from the bank.
        let baseBank = snapshot.bank.omittingContactAnswers()
        let fetched = await BlockingWork.value { () -> (contacts: [String: String], warning: String?) in
            guard case let .configured(jarvis) = JarvisLocation.load(from: dir) else {
                return ([:], "Jarvis is not configured or is unusable; migrated contact details could not be included in this export.")
            }
            let client = ContactsClient(runner: runner, jarvis: jarvis)
            var found: [String: String] = [:]
            var unreachable = 0
            for (answerKey, jarvisKey) in Bank.jarvisKeyByAnswerKey {
                let reply = client.run(["op": "get", "key": jarvisKey])
                if let text = reply["text"] as? String, !text.isEmpty {
                    found[answerKey] = text
                } else if !Bank.contactNeverStored(reply) {
                    // Anything but a value or "that contact was never stored" is a reply that did not deliver.
                    unreachable += 1
                }
            }
            let warn = unreachable > 0
                ? "Jarvis was unreachable; some or all migrated contact details could not be included in this export."
                : nil
            return (found, warn)
        }
        do {
            let merged = baseBank.mergingContacts(fetched.contacts)
            let data = try Editing.exportData(merged)
            let entry = ActivityEntry(source: .app, event: .export, counts: ["answers": merged.answers.count])
            Task { await self.appendActivity(store, entry) }
            return (data, fetched.warning)
        } catch {
            actionError = "Export failed: \(error)"
            return nil
        }
    }

    /// Run `vani data export --out <url> --json` to package the personal stores.
    func exportAllData(to url: URL) async {
        let runner = draftRunner
        let outPath = url.path
        let outcome = await BlockingWork.value { runner.runDataCommand(["export", "--out", outPath, "--json"]) }
        if outcome.ok {
            notice = "Exported all Vani data to \(url.lastPathComponent)."
        } else {
            actionError = "Export all data failed: \(outcome.message)"
        }
    }

    /// Clear all saved answers in the App Group bank under lock.
    func clearBank() async {
        guard let store else { return }
        bankGeneration += 1
        let previous = activityStamp
        let epoch = activityEpoch
        let result: Result<(Snapshot, BankStore.ActivityStamp, [ActivityEntry]?, String?), Error> = await BlockingWork.value {
            do {
                // The answers can be cleared while the pre-import backup (the answers before the last
                // import) survives: that is reported, never shown as a full clear.
                var leftover: String?
                let snap: Snapshot
                do {
                    snap = try store.clearBank()
                } catch let kept as BankStore.BackupNotRemoved {
                    snap = kept.snapshot
                    leftover = kept.description
                }
                try? store.log(ActivityEntry(source: .app, event: .delete, counts: ["cleared": 1]))
                let stamp = store.activityStamp()
                let entries: [ActivityEntry]? = stamp == previous ? nil : (try? store.recentActivity())
                return .success((snap, stamp, entries, leftover))
            } catch {
                return .failure(error)
            }
        }
        switch result {
        case let .success((snap, stamp, entries, leftover)):
            bankGeneration += 1
            if snap.rev >= snapshot.rev {
                snapshot = snap
                if stamp != activityStamp, epoch == activityEpoch, let entries {
                    activityStamp = stamp
                    activity = entries
                }
            }
            if let leftover {
                hasPreImportBackup = store.hasPreImportBackup()
                actionError = "Cleared the saved answers, but \(leftover). Clear the bank again to retry."
                return
            }
            hasPreImportBackup = false
            notice = "Cleared all saved answers from the bank."
        case let .failure(error):
            bankGeneration += 1
            actionError = "Could not clear bank: \(error)"
        }
    }

    /// Export raw `activity.jsonl` bytes for saving from the Activity toolbar.
    func exportActivityData() -> Data? {
        guard let store else { return nil }
        do {
            return try store.exportActivityData()
        } catch {
            actionError = "Could not export activity log: \(error)"
            return nil
        }
    }

    /// Clear `activity.jsonl` and rotated `activity.1.jsonl` under lock.
    func clearActivity() async {
        guard let store else { return }
        // The stamp is taken under the deletion lock: an entry a native host appends after the lock is
        // released changes the files' stamp, so the next refreshActivity reads it instead of skipping it.
        let outcome: Result<BankStore.ActivityStamp, Error> = await BlockingWork.value {
            Result { try store.clearActivity() }
        }
        let cleared: BankStore.ActivityStamp
        switch outcome {
        case let .success(stamp):
            cleared = stamp
        case let .failure(error):
            actionError = "Could not clear activity log: \(String(describing: error))"
            return
        }
        activityEpoch += 1
        activityStamp = cleared
        activity = []
        notice = "Cleared the activity log."
    }

    func quarantineCorruptBank() {
        guard let store else { return }
        do {
            if let moved = try store.quarantineCorruptBank() {
                notice = "The unreadable bank was moved to \(moved.lastPathComponent) in the store folder; starting empty."
            }
            reload()
        } catch {
            presentActionError(UserFacingErrorMapper.map(error))
        }
    }

    // MARK: - Browsers

    var allowedChromeExtensionIDs: [String] {
        ChromeConnector.resolvedExtensionIDs(primary: extensionID, includeDefault: allowUnpackedChromeExtension)
    }

    func refreshChrome() {
        let ids = allowedChromeExtensionIDs
        var out: [ChromeConnector.Browser: ChromeConnector.Status] = [:]
        for b in ChromeConnector.Browser.allCases { out[b] = connector.status(b, extensionIDs: ids) }
        chromeStatus = out
    }

    func connect(_ browser: ChromeConnector.Browser) {
        do {
            try connector.connect(browser, extensionIDs: allowedChromeExtensionIDs)
            notice = "\(browser.rawValue) can now reach Vani Apply. Reload the extension in chrome://extensions."
        } catch {
            let mapped = UserFacingErrorMapper.map(error)
            presentActionError(
                UserFacingError(
                    message: "Could not connect \(browser.rawValue): \(mapped.message)",
                    technicalDetail: mapped.technicalDetail,
                    canRetry: true,
                    recoveryHint: mapped.recoveryHint
                ),
                onRetry: { [weak self] in self?.connect(browser) }
            )
        }
        refreshChrome()
    }

    func disconnect(_ browser: ChromeConnector.Browser) {
        do { try connector.disconnect(browser) } catch {
            let mapped = UserFacingErrorMapper.map(error)
            presentActionError(
                UserFacingError(
                    message: "Could not disconnect \(browser.rawValue): \(mapped.message)",
                    technicalDetail: mapped.technicalDetail,
                    canRetry: true,
                    recoveryHint: mapped.recoveryHint
                ),
                onRetry: { [weak self] in self?.disconnect(browser) }
            )
        }
        refreshChrome()
    }

    func refreshSafari() {
        if DemoMode.root != nil { safariEnabled = true; return }
        Self.safariState(Self.safariExtensionID) { [weak self] enabled, message in
            self?.safariEnabled = enabled
            self?.safariStateError = message
        }
    }

    func openSafariSettings() {
        guard External.mayPresent("Safari settings") else { return }
        Self.showSafariSettings(Self.safariExtensionID) { [weak self] message in
            self?.actionError = "Safari: \(message)"
        }
    }

    // Safari answers on a background queue, but the SDK declares the state handler
    // NS_SWIFT_UI_ACTOR, so a closure literal passed straight to it is inferred @MainActor and
    // the runtime flags it as a data race. Each handler is built as a plain @Sendable value first
    // (no actor inferred) and hands its result to the main actor itself.
    nonisolated private static func safariState(_ id: String, _ done: @escaping @MainActor @Sendable (Bool?, String?) -> Void) {
        let handler: @Sendable (SFSafariExtensionState?, Error?) -> Void = { state, error in
            let enabled = state?.isEnabled
            let message = error.map { $0.localizedDescription }
            Task { @MainActor in done(enabled, message) }
        }
        SFSafariExtensionManager.getStateOfSafariExtension(withIdentifier: id, completionHandler: handler)
    }

    nonisolated private static func showSafariSettings(_ id: String, _ failed: @escaping @MainActor @Sendable (String) -> Void) {
        let handler: @Sendable (Error?) -> Void = { error in
            guard let error else { return }
            let message = error.localizedDescription
            Task { @MainActor in failed(message) }
        }
        SFSafariApplication.showPreferencesForExtension(withIdentifier: id, completionHandler: handler)
    }
}
