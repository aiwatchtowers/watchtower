import Foundation
import GRDB
import WatchtowerKit
import WatchtowerSync
import os

/// One hub's Watchman mode: one model per session for the hub session's lifetime, so a hand-over's late outcome lands
/// on the session it was made for and what was typed in a closed sheet outlives the screen. It reads the replica's
/// `watchman_session` records and the outbox's rows of the Watchman kinds under one observation.
@MainActor
final class WatchmanSessionCenter {
    private static let logger = Logger(subsystem: "com.watchtower.mobile", category: "watchman-session")

    var hubName: @MainActor () -> String = { "" }

    private let store: ReplicaStore
    private let outbox: ActionOutbox
    private let now: @Sendable () -> Date
    private let sleep: @Sendable (Duration) async throws -> Void
    private var models: [Int64: WatchmanSessionViewModel] = [:]
    private var state = State()
    private var observation: ResilientObservation?

    struct State: Equatable {
        var records: [Int64: WatchmanSession] = [:]
        var rows: [PendingAction] = []
    }

    /// `now` is the outbox's clock: it stamps the rows the models time.
    init(
        store: ReplicaStore,
        outbox: ActionOutbox,
        now: @escaping @Sendable () -> Date,
        sleep: @escaping @Sendable (Duration) async throws -> Void
    ) {
        self.store = store
        self.outbox = outbox
        self.now = now
        self.sleep = sleep
    }

    func model(sessionID: Int64) -> WatchmanSessionViewModel {
        if let model = models[sessionID] { return model }
        let undelivered: @MainActor () -> String = { [weak self] in
            InboxPhoneText.notDelivered(hub: self?.hubName() ?? "")
        }
        let link = WatchmanSessionViewModel.Link(
            send: { [outbox] id, kind, entity, params in
                _ = try await outbox.enqueue(kind: kind, entityRecordName: entity, params: params, id: id)
            },
            dismiss: { [store] id in
                do {
                    _ = try store.dismissAction(id: id)
                } catch {
                    Self.logger.warning("watchman row not dismissed: \(String(describing: type(of: error)), privacy: .public)")
                }
            },
            withdraw: { [outbox] id in
                do {
                    _ = try await outbox.withdraw(actionID: id)
                } catch {
                    // The tower refuses it by its age.
                    Self.logger.warning("watchman draft not withdrawn: \(String(describing: type(of: error)), privacy: .public)")
                }
            },
            sendError: BoardWriteText.sendError,
            undelivered: undelivered
        )
        let model = WatchmanSessionViewModel(sessionID: sessionID, link: link, now: now) { [now, sleep] moment in
            try await sleep(.seconds(max(0, moment.timeIntervalSince(now()))))
        }
        models[sessionID] = model
        model.receive(record: state.records[sessionID])
        model.receive(rows: state.rows)
        return model
    }

    /// Observes the records and the rows for the session's lifetime.
    func observe() {
        guard observation == nil else { return }
        observation = ResilientObservation(
            name: "watchman-session",
            reader: store.reader,
            observation: { [store] in
                ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion, ReplicaStore.pendingActionsRegion]) { db in
                    try Self.read(store: store, from: db)
                }
                .removeDuplicates()
            },
            onChange: { [weak self] in self?.receive($0) }
        )
    }

    /// A record that does not decode is skipped: that session opens as it did before Watchman (its workchat).
    nonisolated static func read(store: ReplicaStore, from db: Database) throws -> State {
        var state = State()
        for payload in try store.payloads(of: .watchmanSession, from: db) {
            guard let record = try? WatchmanSession.decode(payload: payload) else { continue }
            state.records[record.sessionID] = record
        }
        state.rows = try store.pendingActions(from: db).filter { WatchmanSessionViewModel.kinds.contains($0.action.kind) }
        return state
    }

    func receiveApplied(_ action: ActionRequestPayload) {
        guard WatchmanSessionViewModel.kinds.contains(action.kind) else { return }
        models.values.forEach { $0.receiveApplied(action) }
    }

    func receive(_ next: State) {
        let old = state
        state = next
        for (id, model) in models where old.records[id] != next.records[id] {
            model.receive(record: next.records[id])
        }
        if old.rows != next.rows { models.values.forEach { $0.receive(rows: next.rows) } }
    }
}
