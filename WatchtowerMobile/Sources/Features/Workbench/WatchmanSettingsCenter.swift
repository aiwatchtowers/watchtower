import Foundation
import GRDB
import WatchtowerKit
import WatchtowerSync
import os

/// One hub's Watchman setups: one model per workbench for the session's lifetime, so a save's late outcome lands in
/// the workbench it was made in and a typed goal outlives the screen.
@MainActor
final class WatchmanSettingsCenter {
    private static let logger = Logger(subsystem: "com.watchtower.mobile", category: "watchman-settings")

    /// Where the setup records come from; until it is set the models have no record and show nothing.
    var reading: WatchmanSetupReading? {
        didSet {
            guard let reading else { return }
            models.values.forEach { $0.read(from: reading) }
        }
    }
    var hubName: @MainActor () -> String = { "" }

    private let store: ReplicaStore
    private let outbox: ActionOutbox
    private let now: @Sendable () -> Date
    private let sleep: @Sendable (Duration) async throws -> Void
    private(set) var models: [Int64: WatchmanSettingsModel] = [:]
    private var rows: [PendingAction] = []
    private var observation: ResilientObservation?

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

    func model(workbenchID: Int64) -> WatchmanSettingsModel {
        if let model = models[workbenchID] { return model }
        let undelivered: @MainActor () -> String = { [weak self] in
            InboxPhoneText.notDelivered(hub: self?.hubName() ?? "")
        }
        let link = WatchmanSettingsModel.Link(
            send: { [outbox] id, params in
                _ = try await outbox.enqueue(
                    kind: WatchmanSettingsSetParams.actionKind, entityRecordName: nil, params: try params.wireParams(), id: id)
            },
            dismiss: { [store] id in
                do {
                    _ = try store.dismissAction(id: id)
                } catch {
                    Self.logger.warning("watchman save not dismissed: \(String(describing: type(of: error)), privacy: .public)")
                }
            },
            withdraw: { [outbox] id in
                do {
                    _ = try await outbox.withdraw(actionID: id)
                } catch {
                    // The tower refuses it by its age.
                    Self.logger.warning("watchman save not withdrawn: \(String(describing: type(of: error)), privacy: .public)")
                }
            },
            sendError: BoardWriteText.sendError,
            undelivered: undelivered
        )
        let model = WatchmanSettingsModel(workbenchID: workbenchID, link: link, now: now) { [now, sleep] moment in
            try await sleep(.seconds(max(0, moment.timeIntervalSince(now()))))
        }
        models[workbenchID] = model
        model.receive(rows: rows)
        if let reading {
            model.read(from: reading)
        }
        return model
    }

    /// Observes the outbox's `watchman_act` rows for the session's lifetime.
    func observe() {
        guard observation == nil else { return }
        observation = ResilientObservation(
            name: "watchman-settings",
            reader: store.reader,
            observation: { [store] in
                ValueObservation.tracking(regions: [ReplicaStore.pendingActionsRegion]) { db in
                    try store.pendingActions(from: db).filter { $0.action.kind == .watchmanAct }
                }
                .removeDuplicates()
            },
            onChange: { [weak self] in self?.receive(rows: $0) }
        )
    }

    func receiveApplied(_ action: ActionRequestPayload) {
        models.values.forEach { $0.receiveApplied(action) }
    }

    private func receive(rows: [PendingAction]) {
        self.rows = rows
        models.values.forEach { $0.receive(rows: rows) }
    }
}
