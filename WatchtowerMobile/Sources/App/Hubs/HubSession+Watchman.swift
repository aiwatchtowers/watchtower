import Foundation
import WatchtowerKit
import WatchtowerSync

// MARK: - Watchman (watchman-mode spec)

/// One hub's Watchman: the workbench setups, each session's Watchman mode and the project console's chat (orchestrator
/// spec §5), made, observed and told of applied echoes together.
@MainActor
final class HubWatchman {
    let settings: WatchmanSettingsCenter
    let sessions: WatchmanSessionCenter
    let chat: WatchmanChatClient // the Watchman segment's sends and taps
    private let store: ReplicaStore

    init(
        store: ReplicaStore,
        outbox: ActionOutbox,
        now: @escaping @Sendable () -> Date,
        sleep: @escaping @Sendable (Duration) async throws -> Void
    ) {
        settings = WatchmanSettingsCenter(store: store, outbox: outbox, now: now, sleep: sleep)
        sessions = WatchmanSessionCenter(store: store, outbox: outbox, now: now, sleep: sleep)
        chat = WatchmanChatClient(store: store, outbox: outbox)
        self.store = store
    }

    /// All three observe the replica and the outbox for the session's lifetime.
    func start(hubName: @escaping @MainActor () -> String) {
        settings.hubName = hubName
        // The orchestrator's setup record feeds the Watchman setup card and Project setup (orchestrator spec §5).
        settings.reading = OrchestratorSetupReader(store: store)
        settings.observe()
        sessions.hubName = hubName
        sessions.observe()
        chat.observe(store: store)
    }

    func receiveApplied(_ action: ActionRequestPayload) {
        settings.receiveApplied(action)
        sessions.receiveApplied(action)
        chat.receiveApplied(action)
    }
}

extension HubSession {
    var watchmanSettings: WatchmanSettingsCenter { watchman.settings }
    var watchmanSessions: WatchmanSessionCenter { watchman.sessions }
    var watchmanChat: WatchmanChatClient { watchman.chat }
}
