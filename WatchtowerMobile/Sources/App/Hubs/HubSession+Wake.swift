import Foundation
import WatchtowerHostedRelay
import WatchtowerKit
import WatchtowerSync

extension SessionChatOpenTiming.WakeSocket {
    init(_ verdict: RelayWakeVerdict) {
        switch verdict {
        case .pong: self = .pong
        case .retired: self = .retired
        case .noSocket: self = .noSocket
        }
    }
}

/// Live link R7: the phone's wake timing.
extension HubSession {
    /// The return's fetch read every zone: one `wake_ms` sample (became active → all zones read) in the replica's
    /// latency rows and the log (live link R7). Once per activation.
    func recordWake() {
        guard let activatedAt else { return }
        self.activatedAt = nil
        let readAt = now()
        let ms = Int((readAt.timeIntervalSince(activatedAt) * 1000).rounded())
        let transport = route.map(Self.transportKind(of:)) ?? .cloudKit
        store.recordWake(ms: ms, transport: transport, at: readAt)
        chatRequests.timings.noteWakeRead(ms: ms)
        Self.logger.info("wake: all zones read in \(ms, privacy: .public) ms (\(transport.rawValue, privacy: .public))")
    }

    /// The live transport's wake, its socket verdict left for the next chat open's numbers (board #3119).
    nonisolated static func wake(_ live: any LiveTransport, noting timings: SessionChatOpenTimings) -> @Sendable () async -> Void {
        { [weak timings] in
            await live.wake()
            guard let relay = live as? HostedRelayTransport, let verdict = await relay.lastWakeVerdict() else { return }
            await timings?.noteWakeSocket(SessionChatOpenTiming.WakeSocket(verdict))
        }
    }

    /// Runs `work` in a task of its own and waits for it, the wait (not the work) ending as soon as the caller is
    /// cancelled: a wake that does not stop on cancel never holds the app's leaving fetch.
    nonisolated static func untilCancelled(_ work: @escaping @Sendable () async -> Void) async {
        let (ended, end) = AsyncStream<Void>.makeStream()
        Task {
            await work()
            end.finish()
        }
        for await _ in ended {}
    }

    /// A page a relay pull stored while it still reads the rest (a night's backlog, #2758) reaches the replica and the
    /// heartbeat at once, while the app is active, so the screens do not wait for the whole catch-up. The replica only:
    /// the relay feed, the alerts, `lastSyncAt` and `onFetched` wait for the fetch's end as before, and a skipped
    /// `applyBuffered` stays owed to it. Pages stored during an apply are covered by one more round, not one each. The
    /// hydrator runs one cycle at a time, so this and the fetch's own hydrate never apply the buffer at once. What it
    /// applies counts toward the fetch's answer (`pageApplied`), so a push whose pages landed here still reports new
    /// data. Nothing while a resync sweep is pending: that load keeps no data token until its last page, so each page
    /// apply would re-read the whole buffer so far — the sweep's load waits for its end, as before.
    func applyPulledPage() async {
        guard isActive, !stopped else { return }
        guard (try? store.sweepsAfterFullPull()) == false else { return }
        guard !pageApplyRunning else {
            pageApplyOwed = true
            return
        }
        pageApplyRunning = true
        defer { pageApplyRunning = false }
        repeat {
            pageApplyOwed = false
            do {
                let applied = try await hydrator.hydrateFresh()
                pageApplied += applied.applied + applied.deleted
            } catch {
                Self.logger.error("pulled page apply failed: \(error.localizedDescription, privacy: .public)")
                return
            }
            // The app may have left or the session stopped during the hydrate: the screens are not touched then.
            guard isActive, !stopped else { return }
            readHeartbeat()
        } while pageApplyOwed
    }
}
