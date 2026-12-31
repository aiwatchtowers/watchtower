import Foundation

/// The pulls that go after the answer to a chat request on the relay (session
/// open speed spec, P2): a record whose socket event is lost would otherwise
/// wait for the next safety poll.
///
/// One series per open of a chat screen: `awaiting` holds the chats on screen
/// that have neither a record nor a series yet, and the first request sent
/// takes its chat out, so the requester's 60 s repeats start nothing. One
/// series per hub: a newer chat's request replaces the running one.
@MainActor
final class ChatAnswerChase {
    /// Seconds from the request sent to each attempt.
    static let offsets: [TimeInterval] = [0.3, 0.8, 1.3, 1.8, 2.3, 2.8, 3.3, 3.8]
    /// Attempts before this are skipped with a live socket: the record then
    /// comes inside the event. Later ones pull, the socket may only look alive.
    static let liveSocketSkipBefore: TimeInterval = 1.8

    private let pull: () async throws -> Void
    private let socketLive: () -> Bool
    private let isRefusal: (Error) -> Bool
    private let sleep: (TimeInterval) async -> Void

    private var awaiting: Set<SessionChatRoute> = []
    private var series: (route: SessionChatRoute, task: Task<Void, Never>)?
    /// The pull in flight. It outlives its series (only `stop` cancels it), so
    /// the next series finds it and starts no second one beside it.
    private var pulling: Task<Void, Never>?

    /// `pull` throws; `isRefusal` says whether its error ends the series.
    init(
        pull: @escaping () async throws -> Void,
        socketLive: @escaping () -> Bool,
        isRefusal: @escaping (Error) -> Bool,
        sleep: @escaping (TimeInterval) async -> Void
    ) {
        self.pull = pull
        self.socketLive = socketLive
        self.isRefusal = isRefusal
        self.sleep = sleep
    }

    var isRunning: Bool { series != nil }

    func screenAppeared(_ route: SessionChatRoute) {
        awaiting.insert(route)
    }

    /// The chat's request left the outbox as sent.
    func requestSent(_ route: SessionChatRoute) {
        guard awaiting.remove(route) != nil else { return }
        endSeries()
        let sleep = sleep
        series = (route, Task { [weak self] in
            var elapsed: TimeInterval = 0
            for offset in Self.offsets {
                // The attempts keep their times whatever a pull takes: the
                // pull runs beside this loop, never inside it.
                await sleep(offset - elapsed)
                elapsed = offset
                guard !Task.isCancelled, let self else { return }
                attempt(at: offset)
            }
            self?.series = nil
        })
    }

    func recordArrived(_ route: SessionChatRoute) {
        leave(route)
    }

    func screenClosed(_ route: SessionChatRoute) {
        leave(route)
    }

    /// The app left the foreground or the session stopped. A request sent
    /// after this starts nothing until its screen appears again.
    func stop() {
        awaiting = []
        endSeries()
        pulling?.cancel()
    }

    /// Nothing more to chase for this chat; another chat's series goes on.
    private func leave(_ route: SessionChatRoute) {
        awaiting.remove(route)
        if series?.route == route { endSeries() }
    }

    private func endSeries() {
        series?.task.cancel()
        series = nil
    }

    private func attempt(at offset: TimeInterval) {
        if offset < Self.liveSocketSkipBefore, socketLive() { return }
        // A pull in flight takes this attempt.
        guard pulling == nil else { return }
        let pull = pull
        pulling = Task { [weak self] in
            var refused = false
            do {
                try await pull()
            } catch {
                refused = self?.isRefusal(error) ?? false
            }
            guard let self else { return }
            pulling = nil
            // Refused for the hub, so whichever chat's series runs now ends.
            if refused { endSeries() }
        }
    }
}
