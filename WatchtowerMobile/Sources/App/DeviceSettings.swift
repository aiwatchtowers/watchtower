import ChatUI
import Foundation
import Observation
import os
import UserNotifications
import WatchtowerSync

/// This phone's identity once it is linked to a Mac: everything its
/// `device` record (spec §5.1) carries besides the Settings choices. The
/// link flow creates it from the `LinkStore`; the demo transport uses
/// `DemoSeed.device`.
struct LinkedDevice: Equatable, Sendable {
    let deviceID: String
    let name: String
    let model: String
    let appVersion: String
    let scope: DeviceScope
    let userRecordName: String
}

/// The phone-side Settings choices (spec §10, §13 A4):
/// - "Type into sessions from this phone" (`typing_requested`, default off),
/// - "Start sessions from this phone" (`start_sessions`, default on),
/// - "Answer permission prompts from this phone" (`permissions_requested`,
///   default off, #517): its own request, never implied by typing,
/// - "Notifications on this iPhone" (formerly "When work stops") (`workAlerts`, default on; phone-wide, kept in the
///   app group's defaults). The switch works by saving or deleting each hub's
///   push subscription; the notification extension never reads it.
///
/// The Workbench choices are requests to the Mac: each change rewrites
/// the phone's `device` record while it is linked. Before linking, the
/// choice is only kept, and the link flow sends it with the link record.
/// A choice kept with no hub at all (`unlinkedHubID`, from an earlier
/// build) is every hub's default until a link completes and adopts it.
/// Every choice is persisted in `UserDefaults`, so it survives a relaunch;
/// the Workbench choices per hub (each Mac has its own `device` record),
/// the alerts choice once for the phone (in `alertDefaults`).
/// The record goes out sealed (`SecureTransport`, mobile E2E): the hub
/// drops a plaintext `device` record, and takes a sealed one only when its
/// payload names the sending device.
@MainActor
@Observable
final class DeviceSettings {
    private(set) var typingRequested: Bool
    private(set) var startSessions: Bool
    private(set) var permissionsRequested: Bool
    /// Phone-wide, so `AppEnvironment.setWorkAlerts` sets it on every hub's settings and registers or removes each
    /// hub's push subscription.
    var workAlerts: Bool {
        didSet { alertDefaults.set(workAlerts, forKey: Keys.workAlerts) }
    }

    /// iOS notifications are off for Watchtower (the permission is denied): the `device` record's `notifications_off`
    /// and Settings' line. nil is unknown (never asked, or not read yet). Phone-wide like `workAlerts`: the app
    /// root hands every hub's settings the same answer (`noteNotificationPermission`). The last answer is kept, so a
    /// relaunch that reads the same one has nothing to send.
    private(set) var notificationsOff: Bool? // swiftlint:disable:this discouraged_optional_boolean

    /// Why a toggle went back: its write failed. Cleared once that
    /// setting saves; another setting's save leaves it.
    private(set) var lastError: String?
    /// `lastError` when it explains the typing toggle; the session screen's
    /// Turn On shows only its own failure (board #515).
    var typingError: String? { errorSetting == .typingRequested ? lastError : nil }
    /// `lastError` when it explains the permission-prompt toggle; the
    /// permission card's Turn On shows only its own failure (#517).
    var permissionsError: String? { errorSetting == .permissionsRequested ? lastError : nil }

    /// Set by the environment when the phone links or unlinks.
    var linkedDevice: LinkedDevice?

    @ObservationIgnored private let transport: SecureTransport
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let alertDefaults: UserDefaults
    @ObservationIgnored private let keys: Keys
    @ObservationIgnored private let now: @Sendable () -> Date
    /// The last queued device-record write. Writes run one at a time, in
    /// toggle order, and each sends the choices current when it runs, so the
    /// Mac always ends on the latest state.
    @ObservationIgnored private var lastWrite: Task<Void, Never>?
    /// Per setting, a count of its toggles: a failed write reverts only the
    /// newest one (newest write wins).
    @ObservationIgnored private var generations: [Setting: Int] = [:]
    /// The setting `lastError` explains.
    @ObservationIgnored private var errorSetting: Setting?
    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "DeviceSettings")

    /// The keys of the Workbench choices kept with no hub.
    nonisolated static let unlinkedHubID = "unlinked"

    private enum Setting {
        case typingRequested, startSessions, permissionsRequested
    }

    /// The `UserDefaults` keys: the Workbench choices under the hub's id.
    private struct Keys {
        static let workAlerts = "notifications.workAlerts"
        /// The earlier "New asks" switch: its value carries over once.
        static let legacyNewAskAlerts = "notifications.newAsks"
        static let notificationsOff = "notifications.off"
        let typingRequested: String
        let startSessions: String
        let permissionsRequested: String
        let lastDeviceWrite: String
        /// The `notifications_off` this Mac's hub was last sent (persisted per hub: a session rebuilt later still knows).
        let lastSentNotificationsOff: String

        init(hubID: String) {
            lastDeviceWrite = "hub.\(hubID).device.lastWriteAt"
            lastSentNotificationsOff = "hub.\(hubID).device.lastSentNotificationsOff"
            typingRequested = "hub.\(hubID).device.typingRequested"
            startSessions = "hub.\(hubID).device.startSessions"
            permissionsRequested = "hub.\(hubID).device.permissionsRequested"
        }
    }

    init(
        transport: SecureTransport,
        defaults: UserDefaults,
        alertDefaults: UserDefaults? = nil,
        hubID: String,
        now: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.transport = transport
        self.defaults = defaults
        let alertDefaults = alertDefaults ?? defaults
        self.alertDefaults = alertDefaults
        let keys = Keys(hubID: hubID)
        self.keys = keys
        self.now = now
        // A key the hub never had reads the unlinked choice, without using
        // it up: a candidate's link record carries it, an orphan's session
        // leaves it (`adoptUnlinkedChoices` makes it the hub's own).
        let unlinked = Keys(hubID: Self.unlinkedHubID)
        typingRequested = defaults.object(forKey: keys.typingRequested) as? Bool
            ?? defaults.object(forKey: unlinked.typingRequested) as? Bool ?? false
        startSessions = defaults.object(forKey: keys.startSessions) as? Bool
            ?? defaults.object(forKey: unlinked.startSessions) as? Bool ?? true
        permissionsRequested = defaults.object(forKey: keys.permissionsRequested) as? Bool
            ?? defaults.object(forKey: unlinked.permissionsRequested) as? Bool ?? false
        workAlerts = Self.loadWorkAlerts(alertDefaults: alertDefaults, legacy: defaults)
        notificationsOff = alertDefaults.object(forKey: Keys.notificationsOff) as? Bool
    }

    /// The phone-wide alerts switch. Without a value of its own it takes the old "New asks" one (from either
    /// store), writes it under the new key and drops the old, so the choice is made once.
    private static func loadWorkAlerts(alertDefaults: UserDefaults, legacy: UserDefaults) -> Bool {
        if let own = alertDefaults.object(forKey: Keys.workAlerts) as? Bool { return own }
        let carried = alertDefaults.object(forKey: Keys.legacyNewAskAlerts) as? Bool
            ?? legacy.object(forKey: Keys.legacyNewAskAlerts) as? Bool
        guard let carried else { return true }
        alertDefaults.set(carried, forKey: Keys.workAlerts)
        alertDefaults.removeObject(forKey: Keys.legacyNewAskAlerts)
        legacy.removeObject(forKey: Keys.legacyNewAskAlerts)
        return carried
    }

    /// The link to this hub completed: the choices it shows (a value of
    /// its own, else the unlinked one's) become its own, and the unlinked
    /// choices are dropped, so the next link starts from the defaults.
    func adoptUnlinkedChoices() {
        let unlinked = Keys(hubID: Self.unlinkedHubID)
        guard keys.typingRequested != unlinked.typingRequested else { return }
        for (own, carried, value) in [
            (keys.typingRequested, unlinked.typingRequested, typingRequested),
            (keys.startSessions, unlinked.startSessions, startSessions),
            (keys.permissionsRequested, unlinked.permissionsRequested, permissionsRequested)
        ] {
            if defaults.object(forKey: own) == nil, defaults.object(forKey: carried) != nil {
                defaults.set(value, forKey: own)
            }
            defaults.removeObject(forKey: carried)
        }
    }

    /// A device record older than this is rewritten on the return to the foreground: its `seen_at` is how the
    /// Mac knows this phone is in touch (keep-awake, ask #614).
    nonisolated static let touchAfter: TimeInterval = 3600

    /// Rewrites the `device` record when the last write is older than `touchAfter`. Any write counts (a toggle
    /// carries `seen_at` too). Not linked, or the Mac not accepting writes: nothing is sent. A failed write is
    /// logged and leaves the stamp alone, so the next return retries it.
    func touchIfStale() async {
        guard linkedDevice != nil else { return }
        let last = defaults.object(forKey: keys.lastDeviceWrite) as? Double
        if !notificationWriteOwed, let last, now().timeIntervalSince1970 - last < Self.touchAfter, last <= now().timeIntervalSince1970 { return }
        let prior = lastWrite
        let write = Task { [weak self] in
            await prior?.value
            if await self?.writeDeviceRecord() != nil {
                Self.logger.warning("keep-awake touch not sent; the next return to the foreground tries again")
            }
        }
        lastWrite = write
        await write.value
        await sendAfterWrite?()
    }

    /// Deletes `hubID`'s Workbench choices, its shared-alert seen list and its closed Inbox clearing line (its link
    /// was removed).
    static func removeChoices(of hubID: String, defaults: UserDefaults) {
        let keys = Keys(hubID: hubID)
        defaults.removeObject(forKey: keys.typingRequested)
        defaults.removeObject(forKey: keys.startSessions)
        defaults.removeObject(forKey: keys.permissionsRequested)
        defaults.removeObject(forKey: keys.lastDeviceWrite)
        defaults.removeObject(forKey: keys.lastSentNotificationsOff)
        // A link made again starts with a silent first fetch.
        defaults.removeObject(forKey: SharedAlertPoster.postedDefaultsKey(hubID: hubID))
        defaults.removeObject(forKey: BoardFoldStore.key(hubID: hubID))
        defaults.removeObject(forKey: WatchmanFoldStore.key(hubID: hubID))
        defaults.removeObject(forKey: ChatReadingPlaceStore.defaultsKey(scope: hubID))
        defaults.removeObject(forKey: InboxFreshStartClosed.key(hubID: hubID))
    }

    func setTypingRequested(_ value: Bool) async {
        guard value != typingRequested else { return }
        let previous = typingRequested
        typingRequested = value
        await write(.typingRequested) { [weak self] saved in
            guard let self else { return }
            if saved {
                defaults.set(value, forKey: keys.typingRequested)
            } else {
                typingRequested = previous
            }
        }
    }

    func setStartSessions(_ value: Bool) async {
        guard value != startSessions else { return }
        let previous = startSessions
        startSessions = value
        await write(.startSessions) { [weak self] saved in
            guard let self else { return }
            if saved {
                defaults.set(value, forKey: keys.startSessions)
            } else {
                startSessions = previous
            }
        }
    }

    /// Turning it off revokes on the Mac, as typing does (spec §5.1).
    func setPermissionsRequested(_ value: Bool) async {
        guard value != permissionsRequested else { return }
        let previous = permissionsRequested
        permissionsRequested = value
        await write(.permissionsRequested) { [weak self] saved in
            guard let self else { return }
            if saved {
                defaults.set(value, forKey: keys.permissionsRequested)
            } else {
                permissionsRequested = previous
            }
        }
    }

    /// Whether the `device` record says the alerts switch is off (`work_alerts_off`), which the hub needs to skip a
    /// relay alert: set while the relay is available (`AppEnvironment.add`). With an empty origin the record is
    /// today's, byte for byte.
    @ObservationIgnored var reportsWorkAlertsOff = false

    /// Sends the queue on after a saved record, on a relay route, where a save only queues (`HubSession`); nil
    /// elsewhere. Runs outside the write chain, after the choice is saved: a send can hang on a dead network.
    @ObservationIgnored var sendAfterWrite: (@MainActor () async -> Void)?

    /// The alerts switch moved: the hub hears it in a new `device` record. A failed write is logged and clears the
    /// last write's stamp, so the next return to the foreground sends it (`touchIfStale`); the switch stays as set, its
    /// truth being the phone's. Any other write says it too. Returns whether a write ran: the caller then sends it,
    /// since a relay route's save only queues.
    @discardableResult
    func sendWorkAlertsChange() async -> Bool {
        guard reportsWorkAlertsOff else { return false }
        return await queueOwedWrite("alerts switch")
    }

    /// The notification permission as the phone read it (at launch and on each return to the foreground). The
    /// answer maps to `notificationsOff`: denied is true; authorized, provisional and ephemeral are false; not
    /// determined is unknown, so nothing is said. A different answer is sent in a new `device` record, queued behind the
    /// other writes, which each send the value current when they run (so a racing toggle never erases it). A failed
    /// write (the hub is offline, the save is refused) leaves the stamp cleared and the next return writes
    /// again (`touchIfStale`); no error is shown, the permission being the phone's. Unlinked, the answer is only kept
    /// and the link flow's record carries it. An unchanged answer sends nothing.
    func noteNotificationPermission(_ status: UNAuthorizationStatus) async {
        if applyNotificationPermission(status) {
            await sendNotificationChange()
        }
    }

    /// Takes the reading at once, with no await, so a newer reading never waits behind an older one's write. A
    /// different answer is kept (and persisted) and the write it owes is recorded by clearing the last write's
    /// stamp *before* anything is sent: killed or suspended before the save lands, the relaunch still finds the
    /// write owed (`touchIfStale`), and a save that lands sets the stamp again. Returns whether a record is owed
    /// now (`notificationWriteOwed`): linked, the answer known, and it differs from what this Mac was last sent,
    /// whether or not the answer itself just changed (a session added after another one took the reading owes it).
    @discardableResult
    func applyNotificationPermission(_ status: UNAuthorizationStatus) -> Bool {
        let value: Bool? = switch status { // swiftlint:disable:this discouraged_optional_boolean
        case .denied: true
        case .authorized, .provisional, .ephemeral: false
        case .notDetermined: nil
        @unknown default: nil
        }
        if value != notificationsOff {
            notificationsOff = value
            if let value {
                alertDefaults.set(value, forKey: Keys.notificationsOff)
            } else {
                alertDefaults.removeObject(forKey: Keys.notificationsOff)
            }
        }
        guard notificationWriteOwed else { return false }
        defaults.removeObject(forKey: keys.lastDeviceWrite)
        return true
    }

    /// Whether this Mac's hub still has to be told the current permission: linked, the answer known, and it differs
    /// from what this Mac was last sent. The value is phone-wide (shared defaults) while the sent value is per Mac, so a
    /// session built after another one persisted a new reading still finds its own write owed.
    var notificationWriteOwed: Bool {
        guard linkedDevice != nil, let notificationsOff else { return false }
        return defaults.object(forKey: keys.lastSentNotificationsOff) as? Bool != notificationsOff
    }

    /// Writes the `device` record the reading owes, then sends a relay route's queue. The record carries the value
    /// current when the write runs, so a reading that landed meanwhile is the one sent.
    func sendNotificationChange() async {
        guard await saveNotificationChange() else { return }
        await sendAfterWrite?()
    }

    /// `sendNotificationChange` without the send: the write the reading owes, queued behind the others and awaited.
    /// Returns whether it ran (skipped when, its turn come, the Mac already holds the current permission).
    func saveNotificationChange() async -> Bool {
        await queueOwedWrite("notification permission", onlyIfOwed: true)
    }

    /// A link (a first one or again) writes the hub's `devices` row anew, its `notifications_off` false
    /// (`state.LinkDevice`): that is what this Mac holds now, whatever it was sent before.
    func linkResetTheHubsCopy() {
        defaults.set(false, forKey: keys.lastSentNotificationsOff)
    }

    /// A route move: a relay route's save only queued its record, and that queue stays behind in the old route's own
    /// store, so the stamps of the last write may name a record the Mac never got. They are forgotten: the new
    /// route's session writes the permission it owes at once and the rest at the next return to the foreground.
    func forgetTheLastWrite() {
        defaults.removeObject(forKey: keys.lastDeviceWrite)
        defaults.removeObject(forKey: keys.lastSentNotificationsOff)
    }

    /// Queues a `device` record write behind the others, for a choice that is the phone's own, and waits for it:
    /// a failure is logged and clears the last write's stamp, so the next return to the foreground sends it. Returns
    /// whether a write ran (a link is there to write to). With `onlyIfOwed`, the write is skipped when, its turn
    /// come, the Mac already holds the current permission (a write ahead of it carried it).
    private func queueOwedWrite(_ what: String, onlyIfOwed: Bool = false) async -> Bool {
        guard linkedDevice != nil else { return false }
        var wrote = false
        await enqueueOwedWrite(what, onlyIfOwed: onlyIfOwed) { _ in wrote = true }.value
        return wrote
    }

    /// Appends the write to the queue and returns at once: safe from inside a queued write, which must never await
    /// one queued behind it. `ran` is called once the write ran (not when skipped), with whether it saved.
    private func enqueueOwedWrite(
        _ what: String, onlyIfOwed: Bool, ran: @escaping @MainActor (_ saved: Bool) -> Void
    ) -> Task<Void, Never> {
        let prior = lastWrite
        let write = Task { [weak self] in
            await prior?.value
            guard let self, !onlyIfOwed || notificationWriteOwed else { return }
            let failure = await writeDeviceRecord()
            ran(failure == nil)
            guard failure != nil else { return }
            Self.logger.warning("\(what, privacy: .public) not sent; the next return to the foreground tries again")
            defaults.removeObject(forKey: keys.lastDeviceWrite)
        }
        lastWrite = write
        return write
    }

    /// The `device` record for the current choices, or nil while unlinked.
    func devicePayload() -> DevicePayload? {
        linkedDevice.map { devicePayload(for: $0, linkNonce: nil, unlinked: false, now: now()) }
    }

    /// `device`'s record with the current choices: the link flow writes it
    /// with the scanned code's nonce, and with `unlinked` on unlink.
    func devicePayload(for device: LinkedDevice, linkNonce: String?, unlinked: Bool, now: Date) -> DevicePayload {
        DevicePayload(
            deviceID: device.deviceID,
            name: device.name,
            model: device.model,
            appVersion: device.appVersion,
            scope: device.scope,
            userRecordName: device.userRecordName,
            linkNonce: linkNonce,
            unlinked: unlinked ? true : nil,
            typingRequested: typingRequested,
            startSessions: startSessions,
            permissionsRequested: permissionsRequested,
            seenAt: unlinked ? nil : now,
            updatedAt: now,
            workAlertsOff: reportsWorkAlertsOff && !workAlerts,
            notificationsOff: notificationsOff
        )
    }

    /// Queues one device-record write for a toggle of `setting` behind the
    /// previous write. `apply` persists (saved) or reverts (failed) the
    /// toggle; a failure is applied only while this is the setting's newest
    /// toggle, since a later one owns the value now. It runs before the next
    /// write starts, so a revert is already in the choices that write sends.
    /// Known limit: a revert restores the value from toggle time, which can
    /// differ from what an earlier successful write sent; the phone then
    /// shows it until the next write brings the Mac in line.
    private func write(_ setting: Setting, apply: @escaping @MainActor (_ saved: Bool) -> Void) async {
        let generation = (generations[setting] ?? 0) + 1
        generations[setting] = generation
        let prior = lastWrite
        var saved = false
        let write = Task { [weak self] in
            await prior?.value
            guard let self else { return }
            let failure = await self.writeDeviceRecord()
            guard let failure else {
                apply(true)
                saved = true
                if errorSetting == setting {
                    errorSetting = nil
                    lastError = nil
                }
                return
            }
            guard generations[setting] == generation else { return }
            apply(false)
            lastError = failure
            errorSetting = setting
        }
        lastWrite = write
        await write.value
        if saved { await sendAfterWrite?() }
    }

    /// Saves the device record for the current choices. Returns why the
    /// save failed, or nil when it succeeded or there is no link to write
    /// to yet.
    ///
    /// A reading that changed while the save was in flight (A, D, A: the D save lands after the reading went back to
    /// A, which compared equal to the last-sent A and queued nothing) queues one owed permission write at the back
    /// of the queue, after any pending toggle (whose own write, carrying the current reading, makes it skip). Its
    /// failure is its own (logged, the value still owed through last-sent), never this save's. A write is queued only
    /// while the reading differs from what was just sent, so it cannot loop.
    private func writeDeviceRecord() async -> String? {
        guard let payload = devicePayload() else { return nil }
        do {
            try await transport.save([try CloudRecordFactory.record(for: payload, modifiedAt: payload.updatedAt)])
        } catch {
            Self.logger.error("device record write failed: \(error.localizedDescription, privacy: .public)")
            return "Couldn't update your tower: \(error.localizedDescription)"
        }
        // An omitted flag reads as false on the hub, so the Mac no longer holds the value sent before it.
        if let sent = payload.notificationsOff {
            defaults.set(sent, forKey: keys.lastSentNotificationsOff)
        } else {
            defaults.removeObject(forKey: keys.lastSentNotificationsOff)
        }
        // A save that carried an older permission than the current one is not stamped: a relaunch before the
        // newer save lands would otherwise skip it for an hour.
        if payload.notificationsOff == notificationsOff {
            defaults.set(payload.updatedAt.timeIntervalSince1970, forKey: keys.lastDeviceWrite)
        } else if notificationWriteOwed {
            var saved = false
            let followUp = enqueueOwedWrite("notification permission", onlyIfOwed: true) { saved = $0 }
            // A relay route's save only queues: send it once the follow-up saved, outside the write chain.
            Task { [weak self] in
                await followUp.value
                guard saved else { return }
                await self?.sendAfterWrite?()
            }
        }
        return nil
    }
}
