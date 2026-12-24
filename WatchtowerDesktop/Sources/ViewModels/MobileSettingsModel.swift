import AppKit
import Foundation
import WatchtowerCore

/// Where Settings → Mobile reads the one-time hand-over of Mobile to the Go
/// hub (go hub plan 3 Task 22): `HubAdoptionDriver`'s state through the app
/// (`AppState`). While it is shown the tab shows it instead of the hub.
@MainActor
protocol MobileAdoptionSource: AnyObject {
    var adoptionState: HubAdoptionState { get }
    func retryHandOver() async
    /// **Set up Mobile again** after a hand-over that cannot finish, once the owner confirmed.
    func setUpHandOverAgain() async
}

/// Settings → Mobile over `watchtower hub …` (go hub plan 3 Task 23, spec
/// §12.4): the hub's on/off with its reason, the Mac name, the recordings
/// switch, the transport and who switched it, the linked phones with their
/// transport and grants, the recordings the update kept and the failed
/// phone recordings (Retry, Discard). Every read is `hub … --json`, every
/// write a `hub …` verb; the hub's database is never opened here.
///
/// It reloads every `refreshInterval` while the window is on screen
/// (`windowVisibility`, run by the view's `.task`), after each write, and
/// when the tab is told the hub changed (`HubCenter`'s status and its
/// `switched` / linked pairing events).
@MainActor
@Observable
final class MobileSettingsModel {
    enum State: Equatable {
        case loading
        case off(reason: String)
        case noPhones
        case phones([PhoneRow])
        case adoption(HubAdoptionState)
        case error(String)
    }

    struct PhoneRow: Equatable, Identifiable {
        let id: String
        let name: String
        /// "iCloud" | "Relay" | "Waiting for Relay".
        let transportLabel: String
        let transport: String
        let scope: String
        /// "Linked 12 Oct · Relay", plus who switched when the phone is on the hub's current transport.
        let detailLine: String
        let switchedLine: String?
        let typing, permissions, startSessions: Bool
        let typingRequested, permissionsRequested, startSessionsGranted: Bool
        /// What the phone asks for and the owner has not allowed yet.
        let requests: [String]
        /// The `chat` grant: the phone may use the AI chat (spec 2026-11-15).
        var chat = true
        /// The RC §10 lines (phase 4 Task 8, `withIndicators`), independent
        /// of each other: a free phone on a Relay hub, the actions this Mac's
        /// side has not applied, its relay mailbox full, its last alert.
        var updatesLine: HubLine?
        var undeliveredLine: HubLine?
        /// Push failure visible (#2837): the phone's notifications are off,
        /// and Apple refuses its alerts. Shown above the lines before them.
        var notificationsOffLine: HubLine?
        var apnsFailureLine: HubLine?
        var mailboxLine: HubLine?
        var alertsLine: HubLine?
        /// The phone's own facts (spec 2026-12-12 §3): its work-alerts switch and when the hub last heard from it.
        var workAlertsLine: HubLine?
        var inTouchLine: HubLine?
    }

    struct KeptRecordings: Equatable {
        let count: Int
        let removeAt: Date
        let dir: URL
    }

    /// A phone recording Desktop failed; its audio is kept until the prune.
    struct FailedRecording: Equatable, Identifiable {
        let id: String
        let line: String
        let retryable: Bool
    }

    /// The control a write in flight belongs to: its row shows a spinner and
    /// its control is disabled; the rest stays usable.
    enum Busy: Hashable {
        case toggle, recordings, name
        case phone(String)
        case recording(String)
    }

    /// The grants `hub allow` takes.
    nonisolated static let typingGrant = "typing"
    nonisolated static let permissionsGrant = "permissions"
    nonisolated static let startSessionsGrant = "start_sessions"
    nonisolated static let chatGrant = "chat"
    /// The `Tone.status` name of the iCloud pill.
    nonisolated static let iCloudStatusColor = "blue"

    /// A transport's kind, for its pill: `cloudkit`, `relay`, else waiting (`pending`).
    enum TransportKind: Equatable {
        case iCloud, relay, pending

        init(_ transport: String) {
            switch transport {
            case "cloudkit": self = .iCloud
            case "relay": self = .relay
            default: self = .pending
            }
        }
    }

    nonisolated static let refreshInterval: Duration = .seconds(30)
    nonisolated static let startingRefreshInterval: Duration = .seconds(5)

    private(set) var state: State = .loading
    /// The number (in `readsStarted`) of the last read whose phones were shown.
    private(set) var shownRead = 0
    /// Hub reads started so far; the pairing sheet notes it when a phone links.
    @ObservationIgnored private(set) var readsStarted = 0
    private(set) var recordingsOn = false
    /// False once the hub refused `on` for want of a transcriber: the switch is off-only.
    private(set) var recordingsAvailable = true
    private(set) var recordingsError: String?
    private(set) var macName = ""
    /// The hub's transport as `hub status` names it (`cloudkit`, `relay`).
    private(set) var hubTransport: String?
    /// The warning for the link sheet when the code this Mac issues is Relay-only (#2488 C).
    private(set) var relayOnlyCodeWarning: String?
    private(set) var hubSwitchedLine: String?
    private(set) var hubLine: HubLine?
    /// The hub's Relay lines (phase 4 Task 8), one fact each, any of them at
    /// once; nil while the hub has no relay (`hub status` without `relay`).
    private(set) var relayConnection: HubLine?
    private(set) var relayPushLine: HubLine?
    private(set) var hubQuotaLine: HubLine?
    /// The three above that are set, in the Relay row's order; empty hides the row.
    private(set) var relayLines: [HubLine] = []
    /// Today's off-delete line while the owner's switch is off.
    private(set) var offDeleteLine: String?
    /// Today's iCloud lines (the Swift hub's tab): the build cannot use
    /// iCloud, the account's sentence, CloudKit slowing sync down.
    private(set) var showsNeedsSignedBuild = false
    private(set) var accountLine: String?
    private(set) var throttledSince: Date?
    private(set) var canLink = false
    private(set) var keptRecordings: KeptRecordings?
    private(set) var failedRecordings: [FailedRecording] = []
    /// Set by the writes; settable for the design shots of a write in flight.
    var busy: Set<Busy> = []
    /// The outcome of the last write that needs saying (a Remove, a refusal).
    private(set) var notice: String?
    private(set) var keepAwake: Bool

    var pendingAllow: PhoneRow?
    var pendingStartSessionsAllow: PhoneRow?
    var pendingPermissionsAllow: PhoneRow?
    var pendingRemove: PhoneRow?
    /// The phone the Remove dialog is about, kept while it dismisses.
    private(set) var removeSubject: PhoneRow?
    var pendingDiscard: FailedRecording?
    /// The rename field is up.
    var renaming = false
    /// The rename field's text. Kept apart from `renaming`, which the alert's
    /// dismissal has already cleared by the time Save runs (#1163).
    var renameText = ""
    /// The pairing sheet while it is up.
    private(set) var pairing: MobilePairingModel?
    /// The Always-on host section (AOH Task 29); it reads with this screen's refresh.
    let alwaysOnHost: AlwaysOnHostModel?

    @ObservationIgnored private let cli: MobileHubCLI
    @ObservationIgnored private weak var adoption: (any MobileAdoptionSource)?
    @ObservationIgnored private let pairStreamer: (any HubPairStreaming)?
    /// Retry through Desktop's phone recording queue (it claims and transcribes).
    @ObservationIgnored private let retryInQueue: (@MainActor (String) -> Void)?
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let openInFinder: @MainActor (URL) -> Void
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let sleep: @Sendable (Duration) async -> Void
    @ObservationIgnored private var hubState = ""
    @ObservationIgnored private var loading = false
    @ObservationIgnored private var loadAgain = false

    init(
        cli: (any CLIRunnerProtocol)?,
        adoption: (any MobileAdoptionSource)? = nil,
        retryRecording: (@MainActor (String) -> Void)? = nil,
        pairStreamer: (any HubPairStreaming)? = nil,
        defaults: UserDefaults = .standard,
        openInFinder: @escaping @MainActor (URL) -> Void = { NSWorkspace.shared.open($0) },
        now: @escaping () -> Date = { Date() },
        sleep: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) },
        alwaysOnHost: AlwaysOnHostModel? = nil
    ) {
        self.cli = MobileHubCLI(runner: cli)
        self.alwaysOnHost = alwaysOnHost
        self.adoption = adoption
        self.pairStreamer = pairStreamer
        self.retryInQueue = retryRecording
        self.defaults = defaults
        self.openInFinder = openInFinder
        self.now = now
        self.sleep = sleep
        keepAwake = defaults.object(forKey: Constants.mobileKeepAwakeKey) as? Bool ?? true
    }

    /// The owner's switch: off for `disabled`, on for any other state but a policy's.
    var isOn: Bool {
        if case .off(let reason) = state { return Self.offCopy(reason).toggleOn }
        return true
    }

    // MARK: - Reading

    /// Reads the hub (status, phones, failed recordings); one read at a time,
    /// one more queued. The queued one belongs to another caller, so it runs
    /// in its own task: a poll cancelled by a covered window does not lose the
    /// read after a link. Only the first read shows `.loading`; a failed read
    /// shows the error with Retry.
    func load() async {
        guard !loading else {
            loadAgain = true
            return
        }
        loading = true
        defer { loading = false }
        await readOnce()
        while loadAgain {
            loadAgain = false
            await Task { await readOnce() }.value
        }
    }

    private func readOnce() async {
        readsStarted += 1
        if let adopting = adoption?.adoptionState, adopting.isShown {
            state = .adoption(adopting)
            canLink = false
            alwaysOnHost?.hide()
            return
        }
        do {
            let status = try await cli.status()
            guard status.state != "off" else {
                present(status: status, phones: [], jobs: nil)
                await alwaysOnHost?.load(hubOn: false, iCloud: status.transport == "cloudkit")
                return
            }
            let phones = try await cli.phones()
            // A failed read (a hub with no queue yet, an older CLI) hides the
            // failed recordings and changes nothing else.
            let jobs = try? await cli.recordingJobs()
            present(status: status, phones: phones, jobs: jobs)
            shownRead = readsStarted // reads run one at a time, so this is its own number
            await alwaysOnHost?.load(hubOn: true, iCloud: status.transport == "cloudkit")
        } catch is CancellationError {
            // The tab went away mid-read: what it shows stays.
        } catch {
            guard !Task.isCancelled else { return }
            present(failure: MobileHubCLI.reason(error))
        }
    }

    /// Shows one read of the hub: its status, its phones and its recording
    /// queue (nil when unread).
    func present(status: MobileHubCLI.Status, phones: [MobileHubCLI.Phone], jobs: MobileHubCLI.RecordingJobs?) {
        apply(status)
        guard status.state != "off" else {
            state = .off(reason: status.reason ?? "")
            failedRecordings = []
            return
        }
        let rows = rowsFor(phones, status: status)
        state = rows.isEmpty ? .noPhones : .phones(rows)
        failedRecordings = Self.failedRecordings(jobs)
    }

    /// Shows a read that failed, with its reason.
    func present(failure: String) {
        state = .error(Self.loadFailed(failure))
        canLink = false
    }

    private func apply(_ status: MobileHubCLI.Status) {
        hubState = status.state
        macName = status.name ?? macName
        recordingsOn = status.recordings == "on"
        // A hub paused only for iCloud still links when it has a relay: it
        // issues a Relay code (#2191, ask #1813). The app bundles its own hub,
        // and that fallback ships in the same release as this rule.
        // Only a connected relay, and only for an account that refuses linking:
        // an unread or temporarily unreachable account gets "try again" from
        // the hub, never a Relay code (#2488), so it reads as a plain pause.
        let hasRelay = status.relay?.state == "connected"
        let account = status.cloudKit?.account ?? ""
        let relayLinksWithoutICloud = status.state == "paused" && status.reason == "no_icloud" && hasRelay
            && Self.refusingAccounts.contains(account)
        canLink = (status.state == "running" || relayLinksWithoutICloud)
            && Self.accountAllowsLinking(transport: status.transport, account: status.cloudKit?.account, hasRelay: hasRelay)
        hubLine = if status.state == "off" {
            nil
        } else if relayLinksWithoutICloud {
            HubLine(text: Self.noICloudRelayLine(account), tone: .warning)
        } else {
            Self.hubLine(state: status.state, reason: status.reason)
        }
        offDeleteLine = status.state == "off" ? Self.offDeleteLine(status.offDelete) : nil
        // Only on a known fact: a hub with no status file says neither.
        showsNeedsSignedBuild = status.bridge == "unavailable" || status.cloudKit?.account == "no_entitlement"
        recordingsAvailable = status.transcriber
        let running = status.state != "off"
        // The relay line above already says iCloud is off.
        accountLine = running && !relayLinksWithoutICloud ? status.cloudKit.flatMap { Self.accountLine($0.account) } : nil
        throttledSince = running ? status.cloudKit?.throttledSince : nil
        hubTransport = status.transport
        relayOnlyCodeWarning = if relayLinksWithoutICloud {
            MobilePairingModel.relayOnlyNoICloudWarning(account)
        } else if status.transport == "relay" {
            MobilePairingModel.relayOnlyTransportWarning
        } else {
            nil
        }
        let relay = running ? status.relay : nil
        relayConnection = relay.flatMap { Self.relayConnection($0, now: now()) }
        relayPushLine = relay?.pushOff == true ? HubLine(text: Self.relayPushOff, tone: .warning) : nil
        hubQuotaLine = relay?.quotaHub == true ? HubLine(text: Self.hubQuotaFull, tone: .error) : nil
        relayLines = Self.relayLines(relay, now: now())
        keptRecordings = status.keptRecordings.flatMap { kept in
            kept.count >= 1 ? KeptRecordings(count: kept.count, removeAt: kept.removeAt, dir: URL(fileURLWithPath: kept.dir)) : nil
        }
    }

    private func rowsFor(_ phones: [MobileHubCLI.Phone], status: MobileHubCLI.Status) -> [PhoneRow] {
        let names = Dictionary(phones.map { ($0.deviceID.uppercased(), $0.name) }) { first, _ in first }
        let switched = status.switchedAt.flatMap { at in status.switchedBy.map { (at, $0) } }
        hubSwitchedLine = switched.flatMap { at, by in
            status.transport.map { Self.hubSwitchedLine(to: $0, by: by, at: at, now: now(), names: names) }
        }
        return phones.map { phone in
            let label = Self.transportLabel(phone.transport)
            let switchedLine = switched.flatMap { at, by in
                phone.transport == status.transport ? Self.phoneSwitchedLine(by: by, at: at, now: now(), names: names) : nil
            }
            var requests: [String] = []
            if phone.typingRequested, !phone.typingAllowed { requests.append(Self.typingGrant) }
            if phone.permissionsRequested, !phone.permissionsAllowed { requests.append(Self.permissionsGrant) }
            let row = PhoneRow(
                id: phone.deviceID, name: phone.name, transportLabel: label, transport: phone.transport, scope: phone.scope,
                detailLine: ([Self.scopeLabel(phone.scope), Self.linkedText(phone.linkedAt), label, switchedLine])
                    .compactMap { $0 }.joined(separator: " · "),
                switchedLine: switchedLine,
                typing: phone.typingAllowed, permissions: phone.permissionsAllowed, startSessions: phone.startSessionsAllowed,
                typingRequested: phone.typingRequested, permissionsRequested: phone.permissionsRequested,
                startSessionsGranted: phone.startSessionsGranted, requests: requests,
                chat: phone.chatAllowed ?? true
            )
            return Self.withIndicators(row, phone, hubTransport: status.transport, now: now())
        }
    }

    /// The failed phone recordings Desktop can act on: those it failed itself.
    nonisolated static func failedRecordings(_ listing: MobileHubCLI.RecordingJobs?) -> [FailedRecording] {
        guard let listing, listing.ready else { return [] }
        return listing.jobs.compactMap { job in
            guard job.status == "failed", let failure = job.errorClass.flatMap(PhoneRecordingQueue.FailureClass.init(rawValue:)) else {
                return nil
            }
            return FailedRecording(id: job.uploadID, line: failedRecordingLine(failure), retryable: failure != .missingAudio)
        }
    }

    /// The view's `.task`, keyed on the window's presence: reads now and then
    /// every `refreshInterval` (5 s while the hub starts) until the task is
    /// cancelled. A covered window only stops the reads: its pairing sheet
    /// stays open, since closing the stream closes the code and the phone
    /// scanning it is told it expired. A closed or ordered-out window closes
    /// an open pairing.
    func windowVisibility(_ presence: WindowPresence) async {
        guard presence == .onScreen else {
            if presence == .gone { pairingDismissed() }
            return
        }
        while !Task.isCancelled {
            await load()
            guard !Task.isCancelled else { return }
            await sleep(hubState == "starting" ? Self.startingRefreshInterval : Self.refreshInterval)
        }
    }

    /// The tab left the screen: an open pairing closes.
    func disappeared() {
        pairingDismissed()
    }

    // MARK: - Writes

    func setEnabled(_ on: Bool) async {
        if !on { pairingDismissed() }
        await write(.toggle, MobileHubCLI.enabledArgs(on)) { Self.couldNotSwitch(on, why: $0) }
    }

    /// The recordings switch; an `on` the hub refuses (no transcriber) is
    /// said inline under the switch, which then stays off.
    func setRecordings(_ on: Bool) async {
        busy.insert(.recordings)
        defer { busy.remove(.recordings) }
        do {
            let answer = try await cli.setRecordings(on)
            recordingsOn = answer.recordings == "on"
            if answer.error == "no_transcriber" {
                recordingsAvailable = false
                recordingsError = Self.noTranscriber
            } else {
                recordingsError = nil
            }
        } catch {
            recordingsError = MobileHubCLI.reason(error)
        }
        await load()
    }

    /// The Chat toggle: on by default, so no confirmation either way.
    func setChat(_ row: PhoneRow, _ on: Bool) async {
        await allow(row.id, Self.chatGrant, on)
    }

    func allow(_ id: String, _ grant: String, _ on: Bool) async {
        let name = phone(id)?.name ?? Self.thisPhone
        await write(.phone(id), MobileHubCLI.allowArgs(id, grant, on)) { Self.couldNotChange(grant, name: name, why: $0) }
    }

    func unlink(_ id: String) async {
        guard let phone = phone(id) else { return }
        if await write(.phone(id), MobileHubCLI.unlinkArgs(id), failure: { Self.couldNotRemove(phone.name, why: $0) }) {
            notice = Self.removed(phone)
        }
    }

    /// The Mac name's button: the rename field opens on today's name.
    func requestRename() {
        renameText = macName
        renaming = true
    }

    /// Save in the rename field: it closes and the name is written.
    func saveRename() async {
        renaming = false
        await rename(renameText)
    }

    /// What Remove does to the phone the dialog is about.
    var removeConsequence: String { Self.removeConsequence(scope: removeSubject?.scope ?? "") }

    func rename(_ name: String) async {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed != macName else { return }
        await write(.name, MobileHubCLI.nameArgs(trimmed)) { Self.couldNotRename($0) }
    }

    /// Runs one `hub …` write with its control busy, then reads again. Its
    /// refusal is the notice; true when it went through.
    @discardableResult
    private func write(_ item: Busy, _ args: [String], failure: (String) -> String) async -> Bool {
        busy.insert(item)
        defer { busy.remove(item) }
        let ok: Bool
        do {
            try await cli.run(args)
            notice = nil
            ok = true
        } catch {
            notice = failure(MobileHubCLI.reason(error))
            ok = false
        }
        await load()
        return ok
    }

    private func phone(_ id: String) -> PhoneRow? {
        guard case .phones(let rows) = state else { return nil }
        return rows.first { $0.id == id }
    }

    /// The phone's row in the current list, the id compared without case; nil in any other state.
    func phoneRow(id: String) -> PhoneRow? {
        guard case .phones(let rows) = state else { return nil }
        return rows.first { $0.id.caseInsensitiveCompare(id) == .orderedSame }
    }

    /// The phone's row once a read started after `mark` (a `readsStarted`) has
    /// succeeded: an earlier read may have fetched the phones before the link.
    func phoneRow(id: String, readAfter mark: Int) -> PhoneRow? {
        shownRead > mark ? phoneRow(id: id) : nil
    }

    // MARK: - Confirmations (today's flow: Allow… asks first, Revoke at once)

    func requestAllow(_ phone: PhoneRow) { pendingAllow = phone }
    func requestStartSessionsAllow(_ phone: PhoneRow) { pendingStartSessionsAllow = phone }
    func requestPermissionsAllow(_ phone: PhoneRow) { pendingPermissionsAllow = phone }

    // The confirms take the phone the dialog presented (#1163): by the time a
    // confirm runs, the dialog's dismissal has already cleared the pending
    // property, so reading it there found nothing and wrote nothing.

    func confirmAllow(_ phone: PhoneRow) async {
        pendingAllow = nil
        await allow(phone.id, Self.typingGrant, true)
    }

    func confirmStartSessionsAllow(_ phone: PhoneRow) async {
        pendingStartSessionsAllow = nil
        await allow(phone.id, Self.startSessionsGrant, true)
    }

    func confirmPermissionsAllow(_ phone: PhoneRow) async {
        pendingPermissionsAllow = nil
        await allow(phone.id, Self.permissionsGrant, true)
    }

    func requestRemove(_ phone: PhoneRow) {
        removeSubject = phone
        pendingRemove = phone
    }

    /// The confirmed Remove; the dialog that asks first is the only caller.
    func confirmRemove(_ phone: PhoneRow) async {
        pendingRemove = nil
        await unlink(phone.id)
    }

    // MARK: - Pairing

    func linkPhone() {
        guard canLink, pairing == nil else { return }
        // The sheet shows the notices of its own writes, not an older one.
        notice = nil
        pairing = MobilePairingModel(
            streamer: pairStreamer, macName: macName,
            relayOnlyWarning: { [weak self] in self?.relayOnlyCodeWarning },
            readMark: { [weak self] in self?.readsStarted ?? 0 },
            phoneLookup: { [weak self] in self?.phoneRow(id: $0, readAfter: $1) },
            onLinked: { [weak self] in await self?.load() },
            now: now, sleep: sleep
        )
    }

    /// The sheet closed (Done, Esc, the tab or window went away): the
    /// pairing stream stops and the phone list is read again.
    func pairingDismissed() {
        guard let sheet = pairing else { return }
        pairing = nil
        // An Allow… asked from the sheet closes with it, not on the tab after.
        pendingAllow = nil
        pendingStartSessionsAllow = nil
        pendingPermissionsAllow = nil
        sheet.cancel()
        Task { await self.load() }
    }

    // MARK: - Recordings

    func showKeptRecordingsInFinder() {
        guard let kept = keptRecordings else { return }
        openInFinder(kept.dir)
    }

    /// Retry: Desktop's phone recording queue claims the job again over the
    /// control socket and transcribes it (without a queue: `hub recording claim`).
    func retryRecording(_ id: String) async {
        guard let retryInQueue else {
            await recordingWrite(id, MobileHubCLI.claimArgs(id), failure: Self.couldNotRetry)
            return
        }
        busy.insert(.recording(id))
        defer { busy.remove(.recording(id)) }
        retryInQueue(id)
        await load()
    }

    /// Link a phone needs a usable iCloud account while CloudKit carries the
    /// hub (today: no account or a restricted one hides it); an account not
    /// read yet does not hide it, and a Relay hub, or a CloudKit hub with a
    /// relay (it issues a Relay code), links without iCloud.
    /// The accounts for which the hub answers `no_icloud` (and then falls back to a Relay code).
    nonisolated static let refusingAccounts: Set<String> = ["no_account", "restricted", "no_entitlement"]

    nonisolated static func accountAllowsLinking(transport: String?, account: String?, hasRelay: Bool = false) -> Bool {
        guard !hasRelay, transport == "cloudkit", let account, !account.isEmpty else { return true }
        return account == "available"
    }

    /// "iCloud is slowing sync down": CloudKit has rate-limited the hub for
    /// `slowingAfter` or longer (today's rule).
    var showsSlowingLine: Bool {
        guard let throttledSince else { return false }
        return now().timeIntervalSince(throttledSince) >= Self.slowingAfter
    }

    func requestDiscard(_ recording: FailedRecording) { pendingDiscard = recording }

    /// The confirmed Discard: the audio and the job go (`hub recording discard`).
    func confirmDiscard(_ recording: FailedRecording) async {
        pendingDiscard = nil
        await recordingWrite(recording.id, MobileHubCLI.discardArgs(recording.id), failure: Self.couldNotDiscard)
    }

    private func recordingWrite(_ id: String, _ args: [String], failure: (String) -> String) async {
        await write(.recording(id), args, failure: failure)
    }

    // MARK: - Keep awake and adoption

    /// "Keep this Mac awake for the iPhone" (ask #614), the app's default.
    func setKeepAwake(_ enabled: Bool) {
        defaults.set(enabled, forKey: Constants.mobileKeepAwakeKey)
        keepAwake = enabled
    }

    func retryAdoption() async {
        await adoption?.retryHandOver()
        await load()
    }

    func setUpMobileAgain() async {
        await adoption?.setUpHandOverAgain()
        await load()
    }
}
