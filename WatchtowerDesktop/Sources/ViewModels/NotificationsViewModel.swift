import Foundation
import Observation
import os
import WatchtowerCore
import WatchtowerInterface

/// The Notifications screen (notifications plan Task 11): Go's
/// `notifications.get` answer, and every change sent as one
/// `notifications.*` tower command. The rules live in the daemon's tables,
/// shared with every linked iPhone; this model keeps no copy beyond the last
/// answer. A change shows at once; a write the tower did not take is put
/// back (the state is read again) and its sentence goes to `writeError`.
@MainActor
@Observable
final class NotificationsViewModel {
    /// The last answer; nil until the first read lands.
    private(set) var state: NotificationsState?
    /// Why the last read failed while there is nothing to show.
    private(set) var loadError: String?
    /// Set when a read failed while a state is on screen (the screen keeps
    /// it, now possibly stale); cleared by the next good read.
    private(set) var refreshError: String?
    /// Why the last write did not land, for a `WriteErrorBanner`.
    var writeError: String?
    /// macOS has notifications turned off for Watchtower (the screen asks
    /// the notification center; a test sets it).
    var permissionDenied = false

    @ObservationIgnored private let tower: (any TowerSending)?
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let locale: Locale
    @ObservationIgnored private let phones: (any NotificationRouting)?
    /// This Mac's time zone, sent with quiet hours as `quiet_tz`.
    @ObservationIgnored private let zone: @Sendable () -> String
    /// The routes store's phone count as of the last `load()` (fresher than
    /// the answer's while the screen stays open: pairing does not touch the
    /// notification tables).
    private var storePhones = PhoneCount.unread
    /// The last read failed: the next failure is not logged again.
    @ObservationIgnored private var loadFailing = false
    /// Writes started so far: an answer or a rollback lands only while its
    /// write is the newest, so it never overwrites a newer edit.
    @ObservationIgnored private var writesStarted = 0
    @ObservationIgnored private var writesInFlight = 0
    /// A write failed or an answer was dropped: once no write is in flight
    /// the state is read again.
    @ObservationIgnored private var rereadAfterWrites = false

    private static let logger = Logger(subsystem: "com.watchtower.desktop", category: "notifications")

    static let pausedMacOnly = "Paused on this Mac only. Turn off, then on, to pause everywhere."
    static let pausedPhonesOnly = "Paused on iPhones only."
    static let phoneLimited = "Your organization limits iPhone notifications to agent alerts."
    static let quietEqual = "Pick different start and end times."
    static let towerMissing = "Couldn't reach Watchtower's background service."
    static let refreshFailed = "Couldn't refresh notification settings."
    /// The one category whose iPhone delivery a `workbench_only` policy keeps.
    static let agentsCategory = "agents"

    /// `locale` words the captions' times (the user's time format);
    /// `phones` is the routes store, for its phone count (nil: the answer's
    /// count only); `zone` is this Mac's time zone.
    init(
        tower: (any TowerSending)?,
        defaults: UserDefaults = .standard,
        locale: Locale = .current,
        phones: (any NotificationRouting)? = nil,
        now: @escaping () -> Date = Date.init,
        zone: @escaping @Sendable () -> String = NotificationRoutesStore.systemZone
    ) {
        self.tower = tower
        self.defaults = defaults
        self.locale = locale
        self.phones = phones
        self.zone = zone
        self.now = now
    }

    // MARK: - Reading

    /// Reads the rules. A failed read keeps what is shown and sets
    /// `refreshError`; with nothing shown yet it sets `loadError`. The first
    /// failure of a run of failures is logged.
    func load() async {
        if let phones { storePhones = phones.phoneCount }
        guard let tower else {
            if state == nil { loadError = Self.towerMissing }
            return
        }
        let writesBefore = writesStarted
        do {
            let answer: NotificationsState = try await tower.perform(.notificationsGet) { _ in NotificationsGetRequest() }
            // A write started meanwhile shows a newer edit: this answer is
            // dropped, and the state is read again once the last write
            // lands, so a change this read carried (a phone's edit) is not
            // lost under the write's answer. A write that already ended
            // gets the re-read now.
            guard writesInFlight == 0, writesStarted == writesBefore else {
                if writesInFlight > 0 {
                    rereadAfterWrites = true
                } else {
                    await load()
                }
                return
            }
            state = answer
            loadError = nil
            refreshError = nil
            loadFailing = false
        } catch {
            if !loadFailing {
                Self.logger.error("notifications.get failed: \(error.localizedDescription, privacy: .public)")
            }
            loadFailing = true
            if state == nil {
                loadError = error.localizedDescription
            } else {
                refreshError = Self.refreshFailed
            }
        }
    }

    // MARK: - Writing

    func setRoute(_ kindID: String, _ device: NotificationDevice, _ on: Bool) async {
        await write(.notificationsSetRoute, change: { state in
            guard let index = state.kinds.firstIndex(where: { $0.id == kindID }) else { return }
            switch device {
            case .mac: state.kinds[index].mac = on
            case .phone: state.kinds[index].phone = on
            }
        }, params: { id in
            NotificationsSetRouteRequest(requestID: id, kindID: kindID, device: device.rawValue, on: on)
        })
    }

    /// Every kind of `category` that `device` can take (on the Mac, not an
    /// always-on one), as Go's `SetCategory` does.
    func setCategory(_ category: String, _ device: NotificationDevice, _ on: Bool) async {
        await write(.notificationsSetCategory, change: { state in
            for index in state.kinds.indices where state.kinds[index].category == category {
                let kind = state.kinds[index]
                switch device {
                case .mac where kind.macCapable && !kind.lockedMac: state.kinds[index].mac = on
                case .phone where kind.phoneCapable: state.kinds[index].phone = on
                default: break
                }
            }
        }, params: { id in
            NotificationsSetCategoryRequest(requestID: id, category: category, device: device.rawValue, on: on)
        })
    }

    /// Pause all sets both devices' pause.
    func setPauseAll(_ on: Bool) async {
        await write(.notificationsSetSettings, change: {
            $0.settings.pausedMac = on
            $0.settings.pausedPhone = on
        }, params: { NotificationsSetSettingsRequest(requestID: $0, pausedMac: on, pausedPhone: on) })
    }

    /// Quiet hours, with this Mac's time zone (so a hub on another host
    /// reads them in it from the first save); an empty window (start ==
    /// end) is never sent.
    func setQuiet(enabled: Bool, start: Int, end: Int) async {
        guard Self.quietRangeError(start: start, end: end) == nil else { return }
        let zone = zone()
        await write(.notificationsSetSettings, change: {
            $0.settings.quietEnabled = enabled
            $0.settings.quietStartMin = start
            $0.settings.quietEndMin = end
            $0.settings.quietTZ = zone
        }, params: { id in
            NotificationsSetSettingsRequest(requestID: id, quietEnabled: enabled, quietStartMin: start, quietEndMin: end,
                                            quietTZ: zone)
        })
    }

    /// `away` or `always`.
    func setPhoneMode(_ mode: String) async {
        await write(.notificationsSetSettings, change: { $0.settings.phoneMode = mode },
                    params: { NotificationsSetSettingsRequest(requestID: $0, phoneMode: mode) })
    }

    /// Minutes before a meeting, 0…60 (0 is off).
    func setReminderMinutes(_ minutes: Int) async {
        let clamped = min(max(minutes, 0), 60)
        await write(.notificationsSetSettings, change: { $0.settings.reminderMinutes = clamped },
                    params: { NotificationsSetSettingsRequest(requestID: $0, reminderMinutes: clamped) })
    }

    /// Every kind back to its shipped routes; the settings stay.
    func reset() async {
        await write(.notificationsReset, change: { state in
            for index in state.kinds.indices {
                state.kinds[index].mac = state.kinds[index].defaultMac
                state.kinds[index].phone = state.kinds[index].defaultPhone
            }
        }, params: { NotificationsResetRequest(requestID: $0) })
    }

    /// Shows `change` at once and sends the command. Edits apply in order:
    /// the answer's state replaces the shown one only while this is the
    /// newest write; a write that did not land puts the old state back
    /// (again only while newest) and keeps the tower's sentence in
    /// `writeError`. Once the last write in flight ends after a failure or a
    /// dropped answer, the state is read again.
    private func write<Params: Encodable & Sendable>(
        _ command: TowerCommand,
        change: (inout NotificationsState) -> Void,
        params: (String) -> Params
    ) async {
        guard let tower else {
            writeError = Self.towerMissing
            return
        }
        writesStarted += 1
        let generation = writesStarted
        writesInFlight += 1
        let before = state
        if var changed = state {
            change(&changed)
            state = changed
        }
        do {
            let result: NotificationsWriteResult = try await tower.perform(command, params)
            if generation == writesStarted {
                state = result.state
                writeError = nil
            } else {
                rereadAfterWrites = true
            }
        } catch {
            if generation == writesStarted { state = before }
            writeError = error.localizedDescription
            rereadAfterWrites = true
        }
        writesInFlight -= 1
        if writesInFlight == 0, rereadAfterWrites {
            rereadAfterWrites = false
            await load()
        }
    }

    // MARK: - Read-outs

    /// On while either device is paused.
    var pauseAll: Bool {
        guard let settings = state?.settings else { return false }
        return settings.pausedMac || settings.pausedPhone
    }

    /// Says so when only one device is paused (an old Pause carried over).
    var pauseCaption: String? {
        guard let settings = state?.settings, settings.pausedMac != settings.pausedPhone else { return nil }
        return settings.pausedMac ? Self.pausedMacOnly : Self.pausedPhonesOnly
    }

    /// iPhones linked: the store's count when it has one, else the last
    /// answer's; nil while unknown (the store's last count failed).
    var linkedPhones: Int? {
        switch storePhones {
        case .known(let count): count
        case .unknown: nil
        case .unread: state?.linkedPhones
        }
    }

    /// Nil while the count is unknown: a failed count is not "none".
    var phonesCaption: String? {
        switch linkedPhones {
        case nil: nil
        case 0: "No iPhone linked"
        case 1: "1 iPhone linked"
        case let count?: "\(count) iPhones linked"
        }
    }

    /// The last notice that could not be handed to the iPhone, unless no
    /// iPhone is linked (an unknown count still shows it); nil once a later
    /// one went through (the service removes the key). An earlier day's
    /// failure carries its date. Times follow the user's format (`locale`).
    var emitFailureCaption: String? {
        guard linkedPhones.map({ $0 > 0 }) ?? true,
              let failedAt = defaults.object(forKey: NotificationService.lastEmitFailureKey) as? Date
        else { return nil }
        let style: Date.FormatStyle = Calendar.current.isDate(failedAt, inSameDayAs: now())
            ? Date.FormatStyle(date: .omitted, time: .shortened, locale: locale)
            : Date.FormatStyle(locale: locale).day().month(.abbreviated).hour().minute()
        return "Some notices could not be sent to iPhone · \(failedAt.formatted(style))"
    }

    /// The kinds of `category`, in catalog order.
    func kinds(in category: String) -> [NotificationKindState] {
        state?.kinds.filter { $0.category == category } ?? []
    }

    /// Whether the organization's policy keeps `category` off the iPhone.
    func phoneLimited(_ category: String) -> Bool {
        (state?.phoneLimitedToAgents ?? false) && category != Self.agentsCategory
    }

    /// The category card's caption under a `workbench_only` policy.
    func categoryCaption(_ category: String) -> String? {
        phoneLimited(category) ? Self.phoneLimited : nil
    }

    /// One row's chip; nil for the Mac chip of an always-on kind (the row
    /// shows the lock label instead).
    func kindChip(_ kind: NotificationKindState, _ device: NotificationDevice) -> ToggleChip.State? {
        switch device {
        case .mac:
            if kind.lockedMac { return nil }
            guard kind.macCapable else { return .disabled }
            return kind.mac ? .on : .off
        case .phone:
            guard kind.phoneCapable, !phoneLimited(kind.category) else { return .disabled }
            return kind.phone ? .on : .off
        }
    }

    /// The category header's chip: on or off when its switchable rows
    /// agree, mixed when they differ, disabled when none can be switched.
    func categoryChip(_ category: String, _ device: NotificationDevice) -> ToggleChip.State {
        let states = kinds(in: category).compactMap { kindChip($0, device) }.filter { $0 != .disabled }
        guard let first = states.first else { return .disabled }
        return states.allSatisfy { $0 == first } ? first : .mixed
    }

    /// The equal-times refusal; nil for a usable window.
    static func quietRangeError(start: Int, end: Int) -> String? {
        start == end ? quietEqual : nil
    }

    /// The reminder's value: "Off" at 0, else "N min".
    static func reminderLabel(_ minutes: Int) -> String {
        minutes == 0 ? "Off" : "\(minutes) min"
    }

    /// Minutes after midnight in the user's time format ("22:00", "10:00 PM"):
    /// minutes of the Mac's day, shown as they are, in no time zone.
    static func clock(_ minutes: Int, locale: Locale = .current) -> String {
        Date(timeIntervalSince1970: TimeInterval(minutes * 60))
            .formatted(Date.FormatStyle(date: .omitted, time: .shortened, locale: locale, timeZone: .gmt))
    }
}
