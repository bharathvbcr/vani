import Foundation
import Observation
import ServiceManagement
import Sparkle
import VaniApplyKit

/// Manages Sparkle 2 updates and coordinates `SMAppService` agent teardown
/// before bundle replacement so launchd never retains stale jobs across
/// upgrades or rollbacks.
@MainActor
@Observable
final class SparkleUpdater: NSObject, SPUUpdaterDelegate {
    static let restoreScheduleAfterUpdateKey = "vaniRestoreScheduleAgentAfterUpdate"
    static let pendingReregisterAfterUpdateKey = "vaniPendingAgentReregisterAfterUpdate"

    @ObservationIgnored private var controller: SPUStandardUpdaterController?
    private let enabled: Bool

    init(enabled: Bool = Bundle.main.bundleIdentifier != nil) {
        self.enabled = enabled
        super.init()
        if enabled {
            controller = SPUStandardUpdaterController(
                startingUpdater: true,
                updaterDelegate: self,
                userDriverDelegate: nil
            )
        }
    }

    var canCheckForUpdates: Bool {
        enabled && (controller?.updater.canCheckForUpdates ?? false)
    }

    func checkForUpdates() {
        controller?.checkForUpdates(nil)
    }

    // MARK: - SPUUpdaterDelegate

    nonisolated func updaterWillRelaunchApplication(_ updater: SPUUpdater) {
        Self.teardownAgentsForBundleReplacement()
    }

    nonisolated func updater(
        _ updater: SPUUpdater,
        willInstallUpdateOnQuit item: SUAppcastItem,
        immediateInstallationBlock immediateInstallHandler: @escaping () -> Void
    ) {
        Self.teardownAgentsForBundleReplacement()
    }

    /// Unregisters both LaunchAgents before Sparkle replaces the app bundle,
    /// recording whether the opt-in schedule agent was enabled so the relaunched
    /// bundle re-registers it automatically.
    nonisolated static func teardownAgentsForBundleReplacement() {
        let schedule = SMAppService.agent(plistName: ScheduleAgentConstants.plistName)
        let scheduleStatus = schedule.status
        if scheduleStatus == .enabled || scheduleStatus == .requiresApproval {
            UserDefaults.standard.set(true, forKey: restoreScheduleAfterUpdateKey)
        }
        UserDefaults.standard.set(true, forKey: pendingReregisterAfterUpdateKey)

        let group = DispatchGroup()
        let agent = SMAppService.agent(plistName: AgentConstants.plistName)
        for service in [agent, schedule] {
            group.enter()
            service.unregister { _ in
                group.leave()
            }
        }
        _ = group.wait(timeout: .now() + .seconds(2))
    }
}
