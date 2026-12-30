import Foundation

/// The one wait of a short brief on screen: until its meeting starts, when
/// the feed is read again and Go sends the next line or the sentence.
package enum InboxBriefWait {
    /// Returns true once the wall clock has reached `start`, false when the
    /// task was cancelled first. The sleep runs on the continuous clock, which
    /// counts the time the Mac is asleep, so a start that passed meanwhile
    /// ends it on waking; the wall clock is read after it, because the owner
    /// or the time server can set it back.
    package static func until(
        _ start: Date,
        now: () -> Date = Date.init,
        sleep: (Duration) async throws -> Void = { try await Task.sleep(for: $0, clock: .continuous) }
    ) async -> Bool {
        while !Task.isCancelled {
            let left = start.timeIntervalSince(now())
            guard left > 0 else { return true }
            do { try await sleep(.seconds(left)) } catch { return false }
        }
        return false
    }
}
