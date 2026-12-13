import Foundation
import os
@testable import WatchtowerDesktop

/// A hosted session's clock and reconnect pauses for tests (#1086): a
/// pause is recorded and moves the clock on at once, so no test sleeps.
@MainActor
final class HostedSessionTestClock {
    private(set) var now = ContinuousClock.now
    /// The reconnect pauses taken, in order.
    private(set) var pauses: [Duration] = []
    /// The slow retries' pauses begun while `.lost` (#1242), in order.
    private(set) var slowPauses: [Duration] = []
    /// The slow retries waiting for `fireSlowRetry`, by wait.
    private var slowWaiters: [UUID: CheckedContinuation<Void, Never>] = [:]
    /// The waits whose task was cancelled: marked at once by the
    /// cancellation, while their removal from `slowWaiters` runs later on
    /// the main actor, so a cancelled wait never counts as one waiting.
    nonisolated private let cancelledWaits = OSAllocatedUnfairLock<Set<UUID>>(initialState: [])

    /// The waiting slow retries whose task was not cancelled.
    private var liveWaiters: [UUID] {
        let cancelled = cancelledWaits.withLock { $0 }
        return slowWaiters.keys.filter { !cancelled.contains($0) }
    }

    func advance(by duration: Duration) {
        now += duration
    }

    func clearPauses() {
        pauses = []
    }

    /// Ends the pause of every slow retry waiting: the clock moves on by it
    /// and the look-up goes. With `waiting`, first lets a slow retry just
    /// begun reach its pause (its task may not have run yet), up to a bounded
    /// number of yields; false when none did. A cancelled wait ends by itself
    /// and is not counted: false when only cancelled ones were left.
    @discardableResult
    func fireSlowRetry(waiting: Bool = true) async -> Bool {
        if waiting { _ = await untilSlowRetryWaits() }
        let live = liveWaiters
        let waiters = slowWaiters
        slowWaiters = [:]
        waiters.values.forEach { $0.resume() }
        return !live.isEmpty
    }

    /// Lets a slow retry just begun reach its pause, bounded; false when
    /// none did.
    func untilSlowRetryWaits() async -> Bool {
        var yields = 0
        while liveWaiters.isEmpty, yields < 10_000 {
            await Task.yield()
            yields += 1
        }
        return !liveWaiters.isEmpty
    }

    /// A slow retry's pause: it waits for `fireSlowRetry` (or its task's
    /// cancellation), so `settled` never loops through them.
    private func slowWait(_ pause: Duration) async {
        slowPauses.append(pause)
        let id = UUID()
        await withTaskCancellationHandler {
            await withCheckedContinuation { slowWaiters[id] = $0 }
        } onCancel: { [cancelledWaits] in
            cancelledWaits.withLock { _ = $0.insert(id) }
            Task { @MainActor in self.slowWaiters.removeValue(forKey: id)?.resume() }
        }
        now += pause
    }

    /// Drives `session`'s clock and reconnect pauses; its other waits
    /// (`sleep`) only yield.
    func drive(_ session: HostedTerminalSession) {
        session.now = { self.now }
        session.reconnectSleep = { pause in
            self.pauses.append(pause)
            self.now += pause
        }
        session.slowRetrySleep = { await self.slowWait($0) }
        session.sleep = { _ in await Task.yield() }
    }
}

extension HostedTerminalSession {
    /// Waits out a recovery or a settle: each look-up and the connection it
    /// opens, until no new one follows.
    func settled() async {
        var seen: Task<Void, Never>?
        while let task = recovering, task != seen {
            seen = task
            await task.value
            await connecting?.value
        }
        await connecting?.value
        await settling?.value
    }
}
