import Foundation
import GRDB
import Observation
import WatchtowerKit
import WatchtowerSync
import os

enum WatchmanChatText {
    static let expiredTap = "Too old — nothing changed. Tap again."
    static let notSent = "Not sent"
}

/// The phone's merge-card taps of one hub ("I merged it", Settle anyway, Check again — `watchman.merged`), for the
/// session's lifetime, so a tap's late outcome lands on its card. The console's chat and its taps went with #3058;
/// an older outbox row of theirs is not read here (Not delivered still lists it).
@MainActor
@Observable
final class WatchmanChatClient {
    private static let logger = Logger(subsystem: "com.watchtower.mobile", category: "watchman-chat")

    struct Link {
        var enqueue: @MainActor (_ id: String, _ kind: ActionKind, _ params: [String: JSONValue]) async throws -> Void
        /// Drops a failed outbox row once its outcome is on the screen.
        var dismiss: @MainActor (_ id: String) -> Void
        var sendError: @MainActor (Error) -> String = BoardWriteText.sendError
    }

    enum State: Equatable {
        /// Being written to the outbox.
        case sending
        /// In the outbox: on its way, or waiting for the Mac.
        case queued
        /// The tower refused it (its sentence), or it never left the phone.
        case failed(String)
    }

    struct Tap: Identifiable, Equatable {
        let id: String
        let params: OrchestratorActParams
        var state: State
        /// The tower took it after its 10 minutes: nothing changed, the card stays.
        var expired = false

        var command: OrchestratorActParams.Command? { params.kind }
    }

    private(set) var taps: [Tap] = []

    @ObservationIgnored private let link: Link
    @ObservationIgnored private var observation: ResilientObservation?
    /// Rows this client saw in the outbox: one that leaves without a failure was answered.
    @ObservationIgnored private var seenRows: Set<String> = []

    init(link: Link) {
        self.link = link
    }

    /// The app's client over `outbox` and `store`.
    convenience init(store: ReplicaStore, outbox: ActionOutbox) {
        self.init(link: Link(
            enqueue: { id, kind, params in
                _ = try await outbox.enqueue(kind: kind, entityRecordName: nil, params: params, id: id)
            },
            dismiss: { id in
                do {
                    _ = try store.dismissAction(id: id)
                } catch {
                    Self.logger.warning("watchman row not dismissed: \(String(describing: type(of: error)), privacy: .public)")
                }
            }
        ))
    }

    // MARK: - Reading

    /// The newest tap on the merge card of `item`, if one is still shown.
    func tap(item: Int64) -> Tap? {
        taps.last { $0.command == .merged && $0.params.params.item == item }
    }

    // MARK: - Writing

    /// A merge card's tap. A failed tap on the same item gives way to it.
    func tap(_ params: OrchestratorActParams) async {
        for old in taps where old.params.params.item == params.params.item {
            forget(old.id)
        }
        let tap = Tap(id: params.params.requestID, params: params, state: .sending)
        taps.append(tap)
        do {
            try await link.enqueue(tap.id, OrchestratorActParams.actionKind, try params.wireParams())
            update(tap: tap.id) { if $0.state == .sending { $0.state = .queued } }
        } catch {
            let text = link.sendError(error)
            update(tap: tap.id) { $0.state = .failed(text) }
        }
    }

    /// Drops a tap whose outcome was shown.
    func forget(_ id: String) {
        guard let index = taps.firstIndex(where: { $0.id == id }) else { return }
        if case .failed = taps[index].state { link.dismiss(id) }
        taps.remove(at: index)
    }

    // MARK: - The outbox

    /// Observes the outbox's `watchman_act` rows for the session's lifetime.
    func observe(store: ReplicaStore) {
        guard observation == nil else { return }
        observation = ResilientObservation(
            name: "watchman-chat",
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

    /// The outbox's rows, in full, on every change.
    func receive(rows: [PendingAction]) {
        var present: Set<String> = []
        for row in rows {
            // A merge tap names no workbench: its item finds its card wherever it shows.
            guard let act = OrchestratorActParams(action: row.action), act.kind != nil else { continue }
            present.insert(row.id)
            receive(row: row, act: act)
        }
        // A row that left the outbox without failing was answered: the record shows its outcome.
        for gone in seenRows.subtracting(present) {
            taps.removeAll { $0.id == gone && $0.state != .sending }
        }
        seenRows = present
    }

    /// An `applied` echo: the tower took the tap.
    func receiveApplied(_ action: ActionRequestPayload) {
        taps.removeAll { $0.id == action.id }
    }

    private func receive(row: PendingAction, act: OrchestratorActParams) {
        let state = Self.state(of: row)
        let expired = row.state == .failed && row.reason == .expired
        if let index = taps.firstIndex(where: { $0.id == row.id }) {
            taps[index].state = expired ? .failed(WatchmanChatText.expiredTap) : state
            taps[index].expired = expired
        } else {
            // A tap from before a relaunch.
            var tap = Tap(id: row.id, params: act, state: state, expired: expired)
            if expired { tap.state = .failed(WatchmanChatText.expiredTap) }
            taps.append(tap)
        }
    }

    private static func state(of row: PendingAction) -> State {
        row.state == .failed ? .failed(row.failureText(fallback: WatchmanChatText.notSent)) : .queued
    }

    private func update(tap id: String, _ change: (inout Tap) -> Void) {
        guard let index = taps.firstIndex(where: { $0.id == id }) else { return }
        change(&taps[index])
    }
}
