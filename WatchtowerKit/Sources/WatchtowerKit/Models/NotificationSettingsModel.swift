import Foundation
import Observation
import WatchtowerInterface
import WatchtowerSync

/// When the hub sends to the iPhone (`notifications.set_settings` `phone_mode`).
public enum NotificationPhoneMode: String, CaseIterable, Sendable {
    /// Only while the owner is away from the Mac (the rule before the module).
    case away
    case always

    public var title: String {
        switch self {
        case .away: "When away from Mac"
        case .always: "Always"
        }
    }
}

/// The phone's Settings → Notifications: the shared settings as the `notification_settings` record shows them, and
/// the phone's writes through `notifications_act` (its own column and the global rules). A write shows at once and goes
/// back to the record's value, with `lastError` set, when `send` throws, the hub refuses it, or nobody answers within
/// the hub's window. The device switch (`DeviceSettings.workAlerts`) is the app's, not this model's.
@MainActor
@Observable
public final class NotificationSettingsModel {
    /// What the app does for the model.
    public struct Link {
        /// Queues `notifications_act` under `id` with `{command, params}`; `params` is the command's encoded request.
        let send: @MainActor (_ id: String, _ command: TowerCommand, _ params: Data) async throws -> Void
        /// Removes a failed row from the outbox.
        let dismiss: @MainActor (_ id: String) -> Void
        /// Takes an unanswered write back from the outbox if the tower cannot have it yet.
        let withdraw: @MainActor (_ id: String) async -> Void
        /// The sentence for a `send` that threw.
        let sendError: @MainActor (Error) -> String
        /// The sentence for a write the tower never got.
        let undelivered: @MainActor () -> String

        public init(
            send: @escaping @MainActor (_ id: String, _ command: TowerCommand, _ params: Data) async throws -> Void,
            dismiss: @escaping @MainActor (_ id: String) -> Void,
            withdraw: @escaping @MainActor (_ id: String) async -> Void,
            sendError: @escaping @MainActor (Error) -> String,
            undelivered: @escaping @MainActor () -> String
        ) {
            self.send = send
            self.dismiss = dismiss
            self.withdraw = withdraw
            self.sendError = sendError
            self.undelivered = undelivered
        }
    }

    /// One "By kind" row: a category and how many of its iPhone kinds are on.
    public struct CategoryRow: Equatable, Identifiable, Sendable {
        public let id: String
        public let title: String
        /// "Off" when no iPhone kind of the category is on, else "N of M" over its iPhone-capable kinds.
        public let value: String
    }

    /// One switch of a category's drill-in: the kind's iPhone route.
    public struct KindRow: Equatable, Identifiable, Sendable {
        public let id: String
        public let title: String
        public let caption: String
        public let on: Bool
        public let enabled: Bool
    }

    public static let saveFailed = "Couldn't save the notification settings."
    public static let noAnswer = "Your tower did not answer in 10 minutes. Check that it is on, then try again."
    public static let quietEqual = "Pick different start and end times."
    public static let quietCaption = "In this Mac's time."
    public static let limitedText = "Your organization limits iPhone notifications to agent alerts."
    static let agentsCategory = "agents"
    static let phoneDevice = "phone"
    /// How long a write waits for an answer: the hub's window for `notifications_act` (`watchmanActMaxAge`).
    static let answerWindow: TimeInterval = 600

    /// One write: what it changes on the record and when it was made.
    private struct Write {
        enum Change {
            case route(kindID: String, on: Bool)
            case category(String, on: Bool)
            case settings(NotificationsSetSettingsRequest)
        }

        let id: String
        let change: Change
        let madeAt: Date
        /// The outbox listed the row as pending: a row that leaves it after that was applied.
        var queued = false
        /// The tower applied it; it shows until the next record.
        var applied = false
    }

    /// The last record that read; nil before the first one.
    public private(set) var record: NotificationsState?
    /// The replica was read and holds no `notification_settings-tower` record: a hub that predates the module (an
    /// older Mac), so nothing here can change until it is updated. False before the first read.
    public private(set) var recordMissing = false
    /// The phone has a live connection to its Mac.
    public var online = false
    /// The phone holds the `permissions` grant.
    public var canEdit = false
    /// Why the last write did not land; a new write clears it.
    public private(set) var lastError: String?
    private var writes: [Write] = []
    /// Writes past `answerWindow`: withdrawn, and a late failure of one the tower already had is dismissed unseen.
    @ObservationIgnored private var givenUp: Set<String> = []
    @ObservationIgnored private let link: Link
    @ObservationIgnored private let now: @MainActor () -> Date
    @ObservationIgnored private let wait: @MainActor (Date) async throws -> Void
    @ObservationIgnored private(set) var sending: Task<Void, Never>?
    @ObservationIgnored private(set) var withdrawing: Task<Void, Never>?
    /// Wakes the model when the oldest write's window ends.
    @ObservationIgnored private(set) var timer: Task<Void, Never>?

    /// `wait` returns at the given moment of `now`'s clock.
    public init(
        link: Link,
        now: @escaping @MainActor () -> Date = { Date() },
        wait: @escaping @MainActor (Date) async throws -> Void = {
            try await Task.sleep(for: .seconds(max(0, $0.timeIntervalSinceNow)))
        }
    ) {
        self.link = link
        self.now = now
        self.wait = wait
    }

    // MARK: - What the views draw

    /// The record with the writes on their way on top of it.
    public var shown: NotificationsState? {
        guard var state = record else { return nil }
        for write in writes {
            Self.apply(write.change, to: &state)
        }
        return state
    }

    /// The shared rows take a change: the Mac is reachable and the phone holds the grant.
    public var sharedEditable: Bool { online && canEdit }

    public var sharedFooter: String? {
        if !online { return "Connect to your Mac to change these." }
        if !canEdit { return "This iPhone can view these settings but not change them." }
        return "These settings are shared with your Mac."
    }

    /// The organization lets the phone have agent alerts only (MobileSync `workbench_only`).
    public var phoneLimitedToAgents: Bool { record?.phoneLimitedToAgents ?? false }

    /// "Pause all" reads on when either device is paused.
    public var pauseAllOn: Bool {
        guard let settings = shown?.settings else { return false }
        return settings.pausedMac || settings.pausedPhone
    }

    public var pauseCaption: String? {
        guard let settings = shown?.settings else { return nil }
        switch (settings.pausedMac, settings.pausedPhone) {
        case (true, false): return "Paused on the Mac only."
        case (false, true): return "Paused on iPhones only."
        default: return nil
        }
    }

    public var quietEnabled: Bool { shown?.settings.quietEnabled ?? false }
    /// Minutes of the Mac's local day.
    public var quietStartMin: Int { shown?.settings.quietStartMin ?? 0 }
    public var quietEndMin: Int { shown?.settings.quietEndMin ?? 0 }
    public var quietCaption: String { Self.quietCaption }

    public var phoneMode: NotificationPhoneMode {
        shown.flatMap { NotificationPhoneMode(rawValue: $0.settings.phoneMode) } ?? .away
    }

    public var phoneModeTitle: String { phoneMode.title }

    public var categoryRows: [CategoryRow] {
        guard let state = shown else { return [] }
        return state.categories.map { category in
            let capable = state.kinds.filter { $0.category == category.id && $0.phoneCapable }
            let on = capable.filter(\.phone).count
            return CategoryRow(id: category.id, title: category.title, value: on == 0 ? "Off" : "\(on) of \(capable.count)")
        }
    }

    /// The category's kinds in catalog order; a kind the phone cannot get shows disabled.
    public func kinds(in category: String) -> [KindRow] {
        guard let state = shown else { return [] }
        let allowed = sharedEditable && allowsPhone(category)
        return state.kinds.filter { $0.category == category }.map {
            KindRow(id: $0.id, title: $0.title, caption: $0.caption, on: $0.phone, enabled: $0.phoneCapable && allowed)
        }
    }

    /// The drill-in's footer while the organization keeps this category off the phone.
    public func limitedFooter(in category: String) -> String? {
        allowsPhone(category) ? nil : Self.limitedText
    }

    // MARK: - The owner's edits

    public func setPhone(kindID: String, on: Bool) {
        guard let kind = shown?.kinds.first(where: { $0.id == kindID }), kind.phoneCapable, sharedEditable,
              allowsPhone(kind.category), kind.phone != on else { return }
        submit(.route(kindID: kindID, on: on), command: .notificationsSetRoute) {
            try JSONEncoder().encode(NotificationsSetRouteRequest(requestID: $0, kindID: kindID, device: Self.phoneDevice, on: on))
        }
    }

    public func setCategory(_ category: String, on: Bool) {
        guard shown?.categories.contains(where: { $0.id == category }) == true, sharedEditable, allowsPhone(category)
        else { return }
        submit(.category(category, on: on), command: .notificationsSetCategory) {
            try JSONEncoder().encode(
                NotificationsSetCategoryRequest(requestID: $0, category: category, device: Self.phoneDevice, on: on))
        }
    }

    /// Sets or clears both pause flags.
    public func setPauseAll(_ on: Bool) {
        guard let settings = shown?.settings, settings.pausedMac != on || settings.pausedPhone != on else { return }
        submitSettings { NotificationsSetSettingsRequest(requestID: $0, pausedMac: on, pausedPhone: on) }
    }

    /// Refuses an empty window (`start == end`) here, with `quietEqual`.
    public func setQuiet(enabled: Bool, start: Int, end: Int) {
        guard shown != nil, sharedEditable else { return }
        guard start != end else {
            lastError = Self.quietEqual
            return
        }
        submitSettings {
            NotificationsSetSettingsRequest(requestID: $0, quietEnabled: enabled, quietStartMin: start, quietEndMin: end)
        }
    }

    public func setPhoneMode(_ mode: NotificationPhoneMode) {
        guard mode != phoneMode else { return }
        submitSettings { NotificationsSetSettingsRequest(requestID: $0, phoneMode: mode.rawValue) }
    }

    // MARK: - What arrives

    /// The `notification_settings-tower` record as the replica reads it; nil = the replica holds none. A write the
    /// tower applied shows until this.
    public func apply(record fresh: NotificationsState?) {
        record = fresh
        recordMissing = fresh == nil
        writes.removeAll(where: \.applied)
        settle()
    }

    /// The outbox's rows, in full, on every change.
    public func receive(rows: [PendingAction]) {
        for row in rows where row.state == .failed && givenUp.contains(row.id) {
            givenUp.remove(row.id)
            link.dismiss(row.id)
        }
        for index in writes.indices.reversed() where !writes[index].applied {
            let id = writes[index].id
            if let row = rows.first(where: { $0.id == id }) {
                if row.state == .failed {
                    // The write goes at once: when the Not delivered list later dismisses the row or sends it again,
                    // there is no write left to count as applied (WatchmanSettingsModel's `returnedRows` case).
                    writes.remove(at: index)
                    lastError = Self.isUndelivered(row) ? link.undelivered() : row.failureText(fallback: Self.saveFailed)
                    link.dismiss(id)
                } else {
                    writes[index].queued = true
                }
            } else if writes[index].queued {
                writes[index].applied = true
            }
        }
        settle()
    }

    /// An `applied` echo of any action.
    public func receiveApplied(_ action: ActionRequestPayload) {
        guard let index = writes.firstIndex(where: { $0.id == action.id }) else { return }
        writes[index].applied = true
    }

    // MARK: - Steps

    private func allowsPhone(_ category: String) -> Bool {
        !phoneLimitedToAgents || category == Self.agentsCategory
    }

    private func submitSettings(_ request: @escaping (String) -> NotificationsSetSettingsRequest) {
        guard shown != nil, sharedEditable else { return }
        submit(.settings(request("")), command: .notificationsSetSettings) { try JSONEncoder().encode(request($0)) }
    }

    private func submit(_ change: Write.Change, command: TowerCommand, encode: (String) throws -> Data) {
        let id = UUID().uuidString
        let params: Data
        do {
            params = try encode(id)
        } catch {
            lastError = Self.saveFailed
            return
        }
        lastError = nil
        writes.append(Write(id: id, change: change, madeAt: now()))
        settle()
        sending = Task { [link] in
            do {
                try await link.send(id, command, params)
            } catch {
                // A row in the outbox reports for itself.
                guard let index = writes.firstIndex(where: { $0.id == id }), !writes[index].queued else { return }
                writes.remove(at: index)
                lastError = link.sendError(error)
                settle()
            }
        }
    }

    /// Gives up on writes past their window, then waits for the next one's end.
    private func settle() {
        let time = now()
        let late = writes.filter { !$0.applied && time >= $0.madeAt.addingTimeInterval(Self.answerWindow) }
        if !late.isEmpty {
            givenUp.formUnion(late.map(\.id))
            writes.removeAll { write in late.contains { $0.id == write.id } }
            lastError = Self.noAnswer
            let ids = late.map(\.id)
            withdrawing = Task { [link] in
                for id in ids {
                    await link.withdraw(id)
                }
            }
        }
        timer?.cancel()
        timer = nil
        guard let next = writes.filter({ !$0.applied }).map({ $0.madeAt.addingTimeInterval(Self.answerWindow) }).min()
        else { return }
        timer = Task { [weak self, wait] in
            do {
                try await wait(next)
            } catch {
                return
            }
            guard !Task.isCancelled else { return }
            self?.settle()
        }
    }

    private static func apply(_ change: Write.Change, to state: inout NotificationsState) {
        switch change {
        case let .route(kindID, on):
            for index in state.kinds.indices where state.kinds[index].id == kindID {
                state.kinds[index].phone = on
            }
        case let .category(category, on):
            for index in state.kinds.indices where state.kinds[index].category == category && state.kinds[index].phoneCapable {
                state.kinds[index].phone = on
            }
        case let .settings(request):
            if let value = request.pausedMac { state.settings.pausedMac = value }
            if let value = request.pausedPhone { state.settings.pausedPhone = value }
            if let value = request.quietEnabled { state.settings.quietEnabled = value }
            if let value = request.quietStartMin { state.settings.quietStartMin = value }
            if let value = request.quietEndMin { state.settings.quietEndMin = value }
            if let value = request.phoneMode { state.settings.phoneMode = value }
        }
    }

    private static func isUndelivered(_ row: PendingAction) -> Bool {
        row.delivery == .undelivered || row.undeliveredReason != nil
    }
}
