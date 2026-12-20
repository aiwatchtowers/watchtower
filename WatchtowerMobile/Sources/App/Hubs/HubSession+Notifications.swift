import Foundation
import GRDB
import os
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

// MARK: - Settings → Notifications (notifications module, Task 13)

/// One hub's Settings → Notifications: one `NotificationSettingsModel` for the session's lifetime, so a write's late
/// outcome lands on the model it was made on, fed the `notification_settings-tower` record, the outbox's
/// `notifications_act` rows and their applied echoes. Writes go out as `notifications_act` `{command, params}`.
@MainActor
final class NotificationSettingsCenter {
    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "notification-settings")

    let model: NotificationSettingsModel
    /// The row the owner changed last (`NotificationsSettingsRowID`): a reverted write's error shows under it, on
    /// whichever screen draws it, and outlives leaving the screen.
    var lastEdited: String?
    var hubName: @MainActor () -> String = { "" }

    private let store: ReplicaStore
    private var reading: AnyObject?
    /// Starts watching the `notification_settings-tower` record (`NotificationSettingsReader.observe`); a test fakes it.
    var observeRecord: (
        _ onError: @escaping @MainActor () -> Void, _ onChange: @escaping @MainActor (NotificationsState?) -> Void
    ) -> AnyObject
    private var observation: ResilientObservation?

    /// `now` is the outbox's clock: it stamps the rows the model times.
    init(
        store: ReplicaStore,
        outbox: ActionOutbox,
        now: @escaping @Sendable () -> Date,
        sleep: @escaping @Sendable (Duration) async throws -> Void
    ) {
        self.store = store
        observeRecord = { onError, onChange in
            NotificationSettingsReader(store: store).observe(onError: onError, onChange: onChange)
        }
        var name: @MainActor () -> String = { "" }
        let link = Self.link(
            send: { id, params in
                _ = try await outbox.enqueue(kind: .notificationsAct, entityRecordName: nil, params: params, id: id)
            },
            dismiss: { id in
                do {
                    _ = try store.dismissAction(id: id)
                } catch {
                    Self.logger.warning("notification setting not dismissed: \(String(describing: type(of: error)), privacy: .public)")
                }
            },
            withdraw: { id in
                do {
                    _ = try await outbox.withdraw(actionID: id)
                } catch {
                    // The hub refuses it by its age.
                    Self.logger.warning("notification setting not withdrawn: \(String(describing: type(of: error)), privacy: .public)")
                }
            },
            hubName: { name() }
        )
        model = NotificationSettingsModel(link: link, now: now) { moment in
            try await sleep(.seconds(max(0, moment.timeIntervalSince(now()))))
        }
        name = { [weak self] in self?.hubName() ?? "" }
    }

    /// The model's link over `notifications_act`: `send` gets the action's params, `{command, params}`.
    static func link(
        send: @escaping @MainActor (_ id: String, _ params: [String: JSONValue]) async throws -> Void,
        dismiss: @escaping @MainActor (String) -> Void,
        withdraw: @escaping @MainActor (String) async -> Void,
        hubName: @escaping @MainActor () -> String
    ) -> NotificationSettingsModel.Link {
        let undelivered: @MainActor () -> String = { InboxPhoneText.notDelivered(hub: hubName()) }
        return NotificationSettingsModel.Link(
            send: { id, command, params in try await send(id, try wireParams(command: command, params: params)) },
            dismiss: dismiss,
            withdraw: withdraw,
            sendError: BoardWriteText.sendError,
            undelivered: undelivered
        )
    }

    /// `notifications_act`'s params: the tower command and its encoded request, keys as the request wrote them.
    static func wireParams(command: TowerCommand, params: Data) throws -> [String: JSONValue] {
        ["command": .string(command.rawValue), "params": try JSONDecoder().decode(JSONValue.self, from: params)]
    }

    /// The record reaches the model from the first time a screen asks for it until the session ends.
    /// An observation that failed is dropped, so the next screen to ask starts a new one.
    func startReading() {
        guard reading == nil else { return }
        // A failure can come before `observeRecord` returns: that token is dead and is not kept.
        var failed = false
        let onError: @MainActor () -> Void = { [weak self] in
            failed = true
            self?.reading = nil
        }
        let token = observeRecord(onError) { [weak model] in model?.apply(record: $0) }
        if !failed { reading = token }
    }

    /// Observes the outbox's `notifications_act` rows for the session's lifetime.
    func observe() {
        guard observation == nil else { return }
        observation = ResilientObservation(
            name: "notification-settings",
            reader: store.reader,
            observation: { [store] in
                ValueObservation.tracking(regions: [ReplicaStore.pendingActionsRegion]) { db in
                    try store.pendingActions(from: db).filter { $0.action.kind == .notificationsAct }
                }
                .removeDuplicates()
            },
            onChange: { [weak model] in model?.receive(rows: $0) }
        )
    }

    /// The session's reachability and grant, as the screens read them (`AppEnvironment.notificationSettingsInputs`).
    func apply(_ inputs: NotificationSettingsInputs) {
        if model.online != inputs.online { model.online = inputs.online }
        if model.canEdit != inputs.canEdit { model.canEdit = inputs.canEdit }
    }

    /// A change the owner made on `row` (`NotificationsSettingsRowID`): its error, if it goes back, shows there.
    func edit(_ row: String, _ write: (NotificationSettingsModel) -> Void) {
        lastEdited = row
        write(model)
    }

    func receiveApplied(_ action: ActionRequestPayload) {
        model.receiveApplied(action)
    }
}

/// The applied observer's hold on the two settings centers: weak, like its other consumers (a center's link holds the
/// outbox that holds the observer).
struct WeakSettingsCenters: @unchecked Sendable {
    weak var watchman: HubWatchman?
    weak var notifications: NotificationSettingsCenter?
}

extension HubSession {
    /// Watchman's setups and the notification settings: the two settings centers writing through the outbox.
    static func makeSettings(
        store: ReplicaStore,
        outbox: ActionOutbox,
        now: @escaping @Sendable () -> Date,
        sleep: @escaping @Sendable (Duration) async throws -> Void
    ) -> (HubWatchman, NotificationSettingsCenter) {
        (HubWatchman(store: store, outbox: outbox, now: now, sleep: sleep),
         NotificationSettingsCenter(store: store, outbox: outbox, now: now, sleep: sleep))
    }
}
