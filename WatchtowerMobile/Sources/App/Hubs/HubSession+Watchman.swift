import Foundation
import WatchtowerKit
import WatchtowerSync

// MARK: - Watchman (watchman-mode spec)

/// One hub's Watchman: the workbench setups and each session's Watchman mode, made, observed and told of applied
/// echoes together.
@MainActor
final class HubWatchman {
    let settings: WatchmanSettingsCenter
    let sessions: WatchmanSessionCenter

    init(
        store: ReplicaStore,
        outbox: ActionOutbox,
        now: @escaping @Sendable () -> Date,
        sleep: @escaping @Sendable (Duration) async throws -> Void
    ) {
        settings = WatchmanSettingsCenter(store: store, outbox: outbox, now: now, sleep: sleep)
        sessions = WatchmanSessionCenter(store: store, outbox: outbox, now: now, sleep: sleep)
    }

    /// Both observe the replica and the outbox for the session's lifetime.
    func start(hubName: @escaping @MainActor () -> String) {
        settings.hubName = hubName
        settings.observe()
        sessions.hubName = hubName
        sessions.observe()
    }

    func receiveApplied(_ action: ActionRequestPayload) {
        settings.receiveApplied(action)
        sessions.receiveApplied(action)
    }
}

extension HubSession {
    var watchmanSettings: WatchmanSettingsCenter { watchman.settings }
    var watchmanSessions: WatchmanSessionCenter { watchman.sessions }
}
