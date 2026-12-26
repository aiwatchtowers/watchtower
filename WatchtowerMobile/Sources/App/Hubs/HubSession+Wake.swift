import Foundation
import WatchtowerHostedRelay
import WatchtowerKit
import WatchtowerSync

extension SessionChatOpenTiming.WakeSocket {
    init(_ verdict: RelayWakeVerdict) {
        switch verdict {
        case .pong: self = .pong
        case .retired: self = .retired
        case .replaced: self = .replaced
        case .noSocket: self = .noSocket
        }
    }
}

/// Live link R7: the phone's wake timing.
extension HubSession {
    /// The return's fetch ended its read: the read's end on `activation`, the return the fetch serves, for the chat
    /// opens' numbers (board #3119, on their monotonic clock); and, for a `.foreground` fetch that read every zone, one
    /// `wake_ms` sample (became active → all zones read) in the replica's latency rows and the log (live link R7),
    /// once per activation. A `.held` read (a zone the transport skipped) marks the return held and makes no sample:
    /// the reads still owed are taken by a later fetch, which never counts as this return's.
    func recordWake(_ activation: SessionChatOpenTimings.Activation?, reach: PullReach, trigger: FetchTrigger) {
        guard reach == .read else {
            if let activation { chatRequests.timings.noteWakeHeld(activation) }
            let read = trigger == .launch ? "launch" : "wake"
            return Self.logger.info("\(read, privacy: .public): a zone's read was held, no sample")
        }
        if let activation { chatRequests.timings.noteWakeRead(activation) }
        guard trigger == .foreground, let activatedAt else { return }
        self.activatedAt = nil
        let readAt = now()
        let ms = Int((readAt.timeIntervalSince(activatedAt) * 1000).rounded())
        let transport = route.map(Self.transportKind(of:)) ?? .cloudKit
        // A wall clock stepped back during the read makes no sample.
        guard ms >= 0 else {
            return Self.logger.info("wake: no sample, the clock went back \(-ms, privacy: .public) ms")
        }
        store.recordWake(ms: ms, transport: transport, at: readAt)
        Self.logger.info("wake: all zones read in \(ms, privacy: .public) ms (\(transport.rawValue, privacy: .public))")
    }

    /// The live transport's wake and its socket verdict (board #3119): the hosted relay's, nil for any other.
    nonisolated static func wake(_ live: any LiveTransport) -> @Sendable () async -> RelayWakeVerdict? {
        {
            if let relay = live as? HostedRelayTransport { return await relay.wakeReporting() }
            await live.wake()
            return nil
        }
    }

    /// Runs the return's wake and hands its verdict to `activation`, the return it belongs to (nil: none to note).
    /// Waits as `untilCancelled` does.
    func wakeNoting(
        _ wake: @escaping @Sendable () async -> RelayWakeVerdict?, for activation: SessionChatOpenTimings.Activation?
    ) async {
        let verdict = await Self.untilCancelled(wake)
        if let activation {
            chatRequests.timings.noteWakeSocket(verdict.map(SessionChatOpenTiming.WakeSocket.init), for: activation)
        }
    }

    /// Runs `work` in a task of its own and waits for its result, the wait (not the work) ending with nil as soon as
    /// the caller is cancelled: a wake that does not stop on cancel never holds the app's leaving fetch, and its late
    /// verdict reaches no one.
    nonisolated static func untilCancelled<T: Sendable>(_ work: @escaping @Sendable () async -> T?) async -> T? {
        let (ended, end) = AsyncStream<T?>.makeStream()
        Task {
            end.yield(await work())
            end.finish()
        }
        for await value in ended { return value }
        return nil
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
            refreshFirstLoad()
        } while pageApplyOwed
    }
}
