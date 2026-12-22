import Foundation

/// Most a main actor that is not blocked may go without running. Work that wrongly waits on the
/// main actor holds it for the whole wait, at least 1 s in every test that uses this (a 5 s lock
/// wait, or a hung child's 1 s timeout), so half of that tells it from a slow machine's hiccup.
let mainActorStallLimit: TimeInterval = 0.5

/// Longest gap between 10 ms main-actor ticks over `seconds`.
@MainActor
func worstMainActorStall(for seconds: TimeInterval) async throws -> TimeInterval {
    var last = Date(), worst: TimeInterval = 0
    let until = Date().addingTimeInterval(seconds)
    while Date() < until {
        try await Task.sleep(nanoseconds: 10_000_000)
        worst = max(worst, Date().timeIntervalSince(last))
        last = Date()
    }
    return worst
}
