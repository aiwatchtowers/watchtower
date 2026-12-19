import Foundation
import WatchtowerCore

/// The Always-on host section of Settings → Mobile (AOH Phase 1 Task 29, UI
/// spec `docs/superpowers/specs/2026-12-13-aoh-phase1-ui-design.md` §2). It reads
/// `aoh status --json` (the status block the daemon last wrote, the link, a
/// removal under way, the removed hosts) and, while the hub runs and a host
/// is linked, `aoh accounts --json`; it runs `aoh accept` (the link sheet),
/// `aoh signin` (an account or a Quick Connection on the host) and
/// `aoh unlink` (Remove, It Is Gone for Good). Reads come with the Mobile
/// screen's own refresh (`MobileSettingsModel.readOnce`), no timer of its own.
///
/// Writers of what it shows (spec §7): the status block has one writer, the
/// primary's daemon; the host's accounts list one, the host's runner;
/// `aoh.json` is written by `aoh accept` and `aoh unlink`, which this model
/// only runs. One stream at a time per window (`busy`): a sign-in, a link or
/// a removal holds it and the section's other buttons are off; two windows
/// racing a removal both follow the same recorded one (`aoh unlink` takes the
/// file's step lock and keeps a removal under way).
///
/// Failures: a read that fails shows the CLI's sentence with Retry; a stream
/// that dies (the CLI crashed, the window closed) leaves nothing half-done
/// here — the next read shows what `aoh.json` holds (the removal goes on in
/// the daemon and shows as Removing… with Retry; a sign-in request expires
/// on the host in 10 min).
@MainActor
@Observable
final class AlwaysOnHostModel {
    enum State: Equatable {
        /// Not drawn: a hand-over runs, or Mobile sync is off with no host.
        case hidden
        case loading
        case error(String)
        case ready
    }

    enum Chip: Equatable {
        case standby, holding, handback, away, waiting, mobileOff
    }

    /// A guide page a line or a row links to (Task 32's pages).
    enum Guide: Hashable {
        case setUpPi, update, fixClock, addKey, setUpAI

        var title: String {
            switch self {
            case .setUpPi: "How to set up a Raspberry Pi"
            case .update: "How to update"
            case .fixClock: "How to fix"
            case .addKey: "How to add one"
            case .setUpAI: "How to set it up"
            }
        }

        var url: URL {
            switch self {
            case .setUpPi, .update, .fixClock: GuideLinks.url(path: "start/always-on-host.md", anchor: nil)
            case .addKey, .setUpAI: GuideLinks.url(path: "connect/always-on-host-ai.md", anchor: nil)
            }
        }
    }

    struct Line: Hashable {
        let text: String
        let tone: MobileSettingsModel.LineTone
        var guide: Guide?
    }

    struct Host: Equatable {
        let name: String
        let detail: String
        let chip: Chip
        let line: String?
        let reasons: [Line]
        let aiCaption: String
        let aiWarning: String?
        /// Mobile sync is off: no accounts, connections or AI row.
        let mobileOff: Bool
    }

    /// The removal of the linked host: what the stream (or `aoh status`) says.
    enum Removal: Equatable {
        /// Removing…, with the step's lines; `canRetry` when no stream of
        /// this window follows it (read from `aoh status` after a restart).
        case running(lines: [String], canRetry: Bool)
        case failed(String)
    }

    struct RemovedHost: Equatable, Identifiable {
        let id: String
        let name: String
    }

    /// A row of "Accounts on the host" or "Quick Connections on the host".
    struct Row: Equatable, Identifiable {
        enum Kind: Hashable {
            case account(source: String, id: Int64)
            case connection(Int64)
            case hostOnly(String)
        }

        let id: Kind
        let title: String
        let caption: String
        let tone: MobileSettingsModel.LineTone
        /// The button's title (Sign In on the Host…, Sign In Again…, Try Again); nil = none.
        let action: String?
    }

    // MARK: - Copy (UI spec §2)

    nonisolated static let sectionTitle = "Always-on host"
    nonisolated static let loadingText = "Checking the always-on host…"
    nonisolated static let retryTitle = "Retry"
    nonisolated static let emptyTitle = "No always-on host"
    nonisolated static let emptyCaption = "An always-on host keeps the briefing, the Inbox and the automations going while this Mac sleeps. "
        + "Phase 1 runs on a Raspberry Pi you set up yourself."
    nonisolated static let linkHostTitle = "Link a Host I Set Up…"
    nonisolated static let iCloudLine = "Linking moves this Mac from iCloud to Relay: an always-on host works only over Relay. "
        + "iPhones linked over iCloud without Relay lose their connection until they subscribe."
    nonisolated static let holdingLine = "This Mac is away or asleep: the host runs the briefing, the Inbox and the automations. "
        + "It hands everything back when this Mac returns."
    nonisolated static let handbackLine = "Bringing back what the host did while this Mac was away."
    nonisolated static let offLine = "Mobile sync is off, so this Mac does not take the workspace back: the host keeps going on its own. "
        + "Turn Mobile sync on to bring it back, or remove the host."
    nonisolated static let removeTitle = "Remove Always-on Host…"
    nonisolated static let aiTitle = "AI on the host"
    nonisolated static let aiKey = "Uses an API key from your Console organization."
    nonisolated static let aiPlan = "Uses a plan sign-in."
    nonisolated static let aiNone = "Set it up in the host's console: an API key from your Console organization (recommended) or a plan sign-in."
    nonisolated static let aiPlanWarning = "Background work on a plan login may be moved to usage credits or stopped by the provider; "
        + "an API key from your Console organization always works."
    nonisolated static let accountsTitle = "Accounts on the host"
    nonisolated static let connectionsTitle = "Quick Connections on the host"
    nonisolated static let signedIn = "Signed in on the host"
    nonisolated static let notOnHost = "Not on the host: its changes wait here until it is"
    nonisolated static let onThisMacOnly = "On this Mac only"
    nonisolated static let notReported = "The host has not reported it yet"
    nonisolated static let goneForGoodRunning = "Deleting the host's workspace copy on the relay…"
    nonisolated static func goneForGoodFailed(_ why: String) -> String { "Couldn't delete the host's copy: \(why)" }
    nonisolated static let lostSignIn = "The host lost this sign-in. Sign in again on the always-on host."
    nonisolated static let signInTitle = "Sign In on the Host…"
    nonisolated static let signInAgainTitle = "Sign In Again…"
    nonisolated static let tryAgainTitle = "Try Again"
    nonisolated static let waitingLine = "Waiting for the browser…"
    nonisolated static let waitingHint = "Finish signing in in your browser. The host keeps the sign-in; this Mac keeps its own."
    nonisolated static let cancelTitle = "Cancel"
    nonisolated static let removingText = "Removing…"
    nonisolated static let removeGoneForGoodTitle = "It Is Gone for Good"
    nonisolated static let defaultHostName = "Always-on host"

    nonisolated static func removeQuestion(_ name: String) -> String { "Remove \u{201C}\(name)\u{201D} from the workspace?" }
    nonisolated static let removeMessage = "What it did while this Mac was away and sent to the relay is brought back first. "
        + "Then it loses its access, its sign-ins and its key."
    nonisolated static let goneForGoodQuestion = "Delete the host's workspace copy on the relay now?"
    nonisolated static let goneForGoodMessage = "Use this when the host is lost or broken; it will not get the removal notice."
    nonisolated static func removedTitle(_ name: String) -> String { "Removed \u{201C}\(name)\u{201D}" }
    nonisolated static let removedCaption = "It erases its keys and sign-ins the next time it is online. If it never comes back "
        + "online, choose It Is Gone for Good; if it comes back without the removal, run watchtower aoh unlink on it."
    nonisolated static func removeFailed(_ why: String) -> String { "Couldn't remove the host: \(why)" }

    // MARK: - State

    private(set) var state: State = .hidden
    private(set) var host: Host?
    /// No host linked: the Empty row, with the iCloud Mac's Relay line.
    private(set) var showsEmpty = false
    private(set) var emptyMovesToRelay = false
    private(set) var removal: Removal?
    private(set) var removedHosts: [RemovedHost] = []
    /// It Is Gone for Good under way, or its failure, per removed row id:
    /// one row's failure stays while another row's runs.
    private(set) var goneForGood: [String: Removal] = [:]
    /// An `aoh unlink` of this window runs (from its start, before the child is up).
    private(set) var unlinkRunning = false
    /// A read has finished: a scroll to the section waits for it.
    private(set) var hasRead = false
    private(set) var accountRows: [Row] = []
    private(set) var connectionRows: [Row] = []
    /// "As of 14:05: the host is away. Sign-ins wait until it is back." — sign-ins are off.
    private(set) var accountsNotice: String?
    private(set) var accountsError: String?
    /// The row whose sign-in waits for the browser.
    private(set) var signingIn: Row.Kind?
    /// The link sheet while it is up.
    private(set) var link: AlwaysOnHostLinkModel?
    /// The Remove confirmation, and It Is Gone for Good's.
    var pendingRemove = false
    var pendingGoneForGood: RemovedHost?

    /// A stream runs (a sign-in or a removal): the section's buttons are off.
    var busy: Bool { signingIn != nil || unlinkRunning }
    var signInsOff: Bool { busy || accountsNotice != nil || host?.mobileOff != false }

    @ObservationIgnored private let cli: AlwaysOnHostCLI
    @ObservationIgnored private let streamer: (any AOHStreaming)?
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private var hubOn = false
    @ObservationIgnored private var iCloud = false
    @ObservationIgnored private var lastStatus: AlwaysOnHostCLI.Status?
    @ObservationIgnored private var lastAccounts: AlwaysOnHostCLI.Accounts?
    /// The outcome of the last sign-in per row, until a read says otherwise.
    @ObservationIgnored private var outcomes: [Row.Kind: Outcome] = [:]
    @ObservationIgnored private var signInStream: HubPairSession?
    @ObservationIgnored private var removalStream: HubPairSession?
    @ObservationIgnored private var removalLines: [String] = []
    /// The Remove's child died without a verdict: the first read that is
    /// shown decides between Removing… (recorded) and this sentence.
    @ObservationIgnored private var diedWithout: String?
    /// The shown failure came from a run whose child was up, so a recorded
    /// removal is most likely its own and keeps the sentence; a failure to
    /// start says nothing about a removal recorded since (the terminal).
    @ObservationIgnored private var failureOwnsRecord = false
    /// Reads overlap (the screen's refresh, a closed sheet, the end of a
    /// removal): only the latest one is shown.
    @ObservationIgnored private var readGeneration = 0
    /// A sign-in cancelled and started again: the old stream's end is dropped.
    @ObservationIgnored private var signInGeneration = 0
    /// When `lastAccounts` was read: a kept list ages with this Mac's clock
    /// from the relay time it carried.
    @ObservationIgnored private var accountsReadAt: Date?

    private enum Outcome: Equatable {
        case signedIn(Date)
        case refused(String, tone: MobileSettingsModel.LineTone, retry: Bool)
    }

    /// The host counts as Away after this long without a heartbeat (D8).
    nonisolated static let awayAfter: TimeInterval = 5 * 60
    /// The accounts list counts as stale after this long (D8, a sign-in request's life).
    nonisolated static let staleAfter: TimeInterval = 10 * 60

    init(cli: (any CLIRunnerProtocol)?, streamer: (any AOHStreaming)?, now: @escaping () -> Date = { Date() }) {
        self.cli = AlwaysOnHostCLI(runner: cli)
        self.streamer = streamer
        self.now = now
    }

    // MARK: - Reading

    /// A hand-over runs: the section is not drawn.
    func hide() {
        state = .hidden
    }

    /// Reads the host (with the Mobile screen's refresh). `hubOn`: the hub
    /// runs (accounts are read through it); `iCloud`: this Mac is on iCloud
    /// (linking moves it to Relay).
    func load(hubOn: Bool, iCloud: Bool) async {
        self.hubOn = hubOn
        self.iCloud = iCloud
        if state == .hidden, hubOn { state = .loading }
        readGeneration += 1
        let generation = readGeneration
        let status: AlwaysOnHostCLI.Status
        do {
            status = try await cli.status()
        } catch is CancellationError {
            return
        } catch {
            guard !Task.isCancelled, generation == readGeneration else { return }
            hasRead = true
            // Mobile sync off: with nothing known the section stays hidden.
            if hubOn || lastStatus?.linked == true { state = .error(MobileHubCLI.reason(error)) }
            return
        }
        guard generation == readGeneration else { return }
        forgetOldHost(status)
        lastStatus = status
        if hubOn, status.linked, status.unlinking == nil {
            do {
                let accounts = try await cli.accounts()
                guard generation == readGeneration else { return }
                lastAccounts = accounts
                accountsReadAt = now()
                accountsError = nil
            } catch is CancellationError {
                return
            } catch {
                guard generation == readGeneration else { return }
                // The list keeps its last report; with none, the sentence says why.
                if lastAccounts == nil { accountsError = MobileHubCLI.reason(error) }
            }
        }
        hasRead = true
        present()
    }

    /// Another host (or none) since the last read: its accounts list and
    /// sign-in outcomes are not this one's.
    private func forgetOldHost(_ status: AlwaysOnHostCLI.Status) {
        guard let last = lastStatus else { return }
        // `aoh status` names no link id while no runner has reported, so a
        // reported `linked_at` that changes or goes away is taken for another
        // host — a list read again beats another host's list shown as this
        // one's. The first report after none is the host the list was read
        // from (a host replaced in between went through a report or a flip).
        let oldAt = last.status?.linkedAt
        let otherHost = last.linked != status.linked || (oldAt != nil && oldAt != status.status?.linkedAt)
        guard otherHost || !status.linked else { return }
        lastAccounts = nil
        accountsReadAt = nil
        outcomes = [:]
    }

    /// Retry after a failed read: the same read with what the screen last said.
    func reload() async {
        await load(hubOn: hubOn, iCloud: iCloud)
    }

    /// Shows the last reads (the design shots and tests call it with their own).
    func present(status: AlwaysOnHostCLI.Status, accounts: AlwaysOnHostCLI.Accounts?, hubOn: Bool, iCloud: Bool = false) {
        self.hubOn = hubOn
        self.iCloud = iCloud
        lastStatus = status
        lastAccounts = accounts
        accountsReadAt = now()
        hasRead = true
        present()
    }

    private func present() {
        guard let status = lastStatus else { return }
        removedHosts = status.removed.filter { !$0.goneForGood }.map {
            RemovedHost(id: $0.workspaceLinkID, name: $0.name.isEmpty ? Self.defaultHostName : $0.name)
        }
        // Only a Mac's (the primary's) link is drawn here.
        let linked = status.linked && status.role != "aoh"
        guard hubOn || linked || !removedHosts.isEmpty || unlinkRunning else {
            state = .hidden
            return
        }
        state = .ready
        showsEmpty = !linked && removedHosts.isEmpty && !unlinkRunning && removal == nil
        emptyMovesToRelay = showsEmpty && iCloud
        host = linked ? hostRow(status.status ?? AlwaysOnHostCLI.Block()) : nil
        if !unlinkRunning {
            goneForGood = goneForGood.filter { id, _ in removedHosts.contains { $0.id == id } }
        }
        if !unlinkRunning {
            let died = diedWithout
            diedWithout = nil
            if let died, linked, status.unlinking == nil {
                failureOwnsRecord = true
                removal = .failed(died)
            } else if let unlinking = status.unlinking, linked {
                // A failure of this window's own run keeps its sentence; its Retry resumes the same removal.
                if case .failed = removal, failureOwnsRecord { return presentAccounts(linked: linked) }
                removal = .running(lines: [Self.stepLine(unlinking.step)], canRetry: true)
            } else if case .running = removal {
                removal = nil
            } else if !linked {
                removal = nil
            }
        }
        presentAccounts(linked: linked)
    }

    private func hostRow(_ block: AlwaysOnHostCLI.Block) -> Host {
        let at = now()
        let chip = chip(block, at: at)
        let line: String? = switch chip {
        case .holding: Self.holdingLine
        case .handback: Self.handbackLine
        case .mobileOff: Self.offLine
        default: nil
        }
        let reasons = hubOn ? Self.reasonLines(block, now: at) : [Self.asOfLine(block.asOf, now: at)].compactMap { $0 }
        let ai: (String, String?) = switch block.llmRoute {
        case "key": (Self.aiKey, nil)
        case "plan": (Self.aiPlan, Self.aiPlanWarning)
        default: (Self.aiNone, nil)
        }
        return Host(
            name: block.peerName.isEmpty ? Self.defaultHostName : block.peerName,
            detail: Self.detailLine(block),
            chip: chip, line: line, reasons: reasons,
            aiCaption: ai.0, aiWarning: ai.1, mobileOff: !hubOn
        )
    }

    private func chip(_ block: AlwaysOnHostCLI.Block, at: Date) -> Chip {
        guard hubOn else { return .mobileOff }
        if block.reasons.contains("removed_suspected") { return .waiting }
        guard block.lease.holder == "aoh" else { return .standby }
        if block.lease.handbackRequested { return .handback }
        if let seen = MobileHubCLI.date(block.peerLastSeen), at.timeIntervalSince(seen) > Self.awayAfter { return .away }
        return .holding
    }

    /// The host is Away: its heartbeat is older than 5 min while it holds the lease.
    var hostAway: Bool { host?.chip == .away }

    // MARK: - Copy built from the block

    /// "Raspberry Pi · linked 3 Dec · version 1.42.0", each part when known.
    nonisolated static func detailLine(_ block: AlwaysOnHostCLI.Block) -> String {
        let kind: String? = switch block.peerKind {
        case "pi": "Raspberry Pi"
        case "server": "Server"
        case "mac": "Mac"
        default: nil
        }
        let linked = MobileHubCLI.date(block.linkedAt).map { "linked \($0.formatted(.dateTime.day().month(.abbreviated)))" }
        let version = block.peerVersion.isEmpty ? nil : "version \(block.peerVersion)"
        return [kind, linked, version].compactMap { $0 }.joined(separator: " · ")
    }

    /// "14:05" today, else "3 Dec".
    nonisolated static func timeText(_ date: Date, now: Date, calendar: Calendar = .current) -> String {
        calendar.isDate(date, inSameDayAs: now)
            ? date.formatted(date: .omitted, time: .shortened)
            : date.formatted(.dateTime.day().month(.abbreviated))
    }

    /// The Mobile-sync-off warning: the row is the host's last report.
    nonisolated static func asOfLine(_ asOf: String, now: Date) -> Line? {
        guard let date = MobileHubCLI.date(asOf) else { return nil }
        return Line(text: "As of \(timeText(date, now: now)), the host's last report: with Mobile sync off this Mac does not hear from it.",
                    tone: .warning)
    }

    /// The reason lines in the order of the spec's table (§2.2).
    nonisolated static func reasonLines(_ block: AlwaysOnHostCLI.Block, now: Date) -> [Line] {
        var lines: [Line] = []
        let reasons = Set(block.reasons)
        let behind = versionBehind(block.peerVersion, block.version)
        if reasons.contains("format_mismatch") || behind {
            let runs = block.peerVersion.isEmpty ? "an older version" : block.peerVersion
            let tail = reasons.contains("format_mismatch") ? " It does not take over until then." : ""
            lines.append(Line(text: "The always-on host runs \(runs), update it.\(tail)", tone: .warning, guide: .update))
        }
        if reasons.contains("relay_unavailable") {
            let since = MobileHubCLI.date(block.relayUnavailableSince).map { " since \(timeText($0, now: now))" } ?? ""
            lines.append(Line(text: "The host has not reached the relay\(since).", tone: .warning))
        }
        if reasons.contains("clock_unsynced") {
            lines.append(Line(text: "The host's clock is off, so it waits. Turn on time sync (NTP) on the host.",
                              tone: .warning, guide: .fixClock))
        }
        if reasons.contains("llm_route_refused") {
            lines.append(Line(text: "The always-on host needs an API key.", tone: .error, guide: .addKey))
        }
        if reasons.contains("llm_login_expired") {
            lines.append(Line(
                text: "The AI sign-in on the always-on host expired. Sign in again in the host's console, or add an API key.",
                tone: .error, guide: .addKey))
        }
        if reasons.contains("needs_relay") {
            lines.append(Line(text: "The always-on host can't take over: this Mac's relay account refused the lease.", tone: .error))
        }
        if reasons.contains("account_unmapped") || !block.stalledAccounts.isEmpty {
            for account in block.stalledAccounts {
                lines.append(Line(text: "Changes for \(account) wait until it is signed in on the always-on host.", tone: .warning))
            }
        }
        if reasons.contains("reseeding") {
            lines.append(Line(text: "Copying the workspace to the host again…", tone: .neutral))
        }
        if reasons.contains("removed_suspected") {
            lines.append(Line(
                text: "The host lost access to the workspace and is waiting. If you removed it, run watchtower aoh unlink on the host.",
                tone: .warning))
        }
        if block.backgroundAI == "paused" {
            lines.append(Line(
                text: "Background AI is paused on the host: it keeps syncing, the briefing waits. "
                    + "Run watchtower ai background allow on the host.",
                tone: .warning))
        }
        return lines
    }

    /// True when `peer` is an older dotted version than `own` (both known).
    nonisolated static func versionBehind(_ peer: String, _ own: String) -> Bool {
        func parts(_ text: String) -> [Int]? {
            let trimmed = text.hasPrefix("v") ? String(text.dropFirst()) : text
            let core = trimmed.split(separator: "-").first.map(String.init) ?? ""
            let numbers = core.split(separator: ".").map { Int($0) }
            guard !numbers.isEmpty, numbers.allSatisfy({ $0 != nil }) else { return nil }
            return numbers.compactMap { $0 }
        }
        guard let peerParts = parts(peer), let ownParts = parts(own) else { return false }
        for index in 0..<max(peerParts.count, ownParts.count) {
            let lhs = index < peerParts.count ? peerParts[index] : 0
            let rhs = index < ownParts.count ? ownParts[index] : 0
            if lhs != rhs { return lhs < rhs }
        }
        return false
    }

    nonisolated static func stepLine(_ step: String) -> String {
        switch step {
        case "handback", "": "Bringing back what the host did…"
        default: "Taking the host's access away…"
        }
    }

    nonisolated static func sourceLabel(_ source: String) -> String {
        switch source {
        case "google": "Google"
        case "slack": "Slack"
        case "jira": "Jira"
        case "linear": "Linear"
        case "imap": "Mail"
        case "calendar": "Calendar"
        default: source.capitalized
        }
    }

    // MARK: - Accounts and Quick Connections (§2.4, §2.5)

    private func presentAccounts(linked: Bool) {
        guard linked, hubOn, removal == nil, let list = lastAccounts else {
            accountRows = []
            connectionRows = []
            accountsNotice = nil
            return
        }
        // The relay's time at the read, moved on by this Mac's clock since.
        let readAt = accountsReadAt ?? now()
        let reference = (MobileHubCLI.date(list.relayNow) ?? readAt).addingTimeInterval(now().timeIntervalSince(readAt))
        // Not found: Go still sends a zero `as_of`.
        let asOf = list.found ? MobileHubCLI.date(list.asOf) : nil
        let stale = asOf.map { reference.timeIntervalSince($0) > Self.staleAfter } ?? !list.found
        if hostAway || stale {
            let when = asOf.map { Self.timeText($0, now: now()) }
            accountsNotice = when.map { "As of \($0): the host is away. Sign-ins wait until it is back." }
                ?? "The host has not reported yet. Sign-ins wait until it does."
        } else {
            accountsNotice = nil
        }
        accountRows = list.accounts.map { account in
            let kind = Row.Kind.account(source: account.source, id: account.id)
            let title = "\(Self.sourceLabel(account.source)) · \(account.display)"
            return row(kind, title: title, hostState: account.hostState, canSignIn: account.source == "google")
        }
        let connections = list.connections.map { connection in
            let shown = row(.connection(connection.id), title: connection.name, hostState: connection.hostState, canSignIn: true,
                            notOnHostCaption: Self.onThisMacOnly)
            // The host's own: signed in there (reported, or a fresh sign-in
            // from here) or a sign-in the host lost; a refusal stays this Mac's.
            return (onHost: shown.caption == Self.signedIn || ["revoked", "error"].contains(connection.hostState), row: shown)
        }
        let hostOnly = list.hostOnlyConnections.map {
            $0.state == "signed_in"
                ? Row(id: .hostOnly($0.name), title: $0.name, caption: Self.signedIn, tone: .neutral, action: nil)
                : Row(id: .hostOnly($0.name), title: $0.name, caption: Self.lostSignIn, tone: .warning, action: nil)
        }
        // §2.5: the host's own connections first, then this Mac's not on the host.
        connectionRows = connections.filter(\.onHost).map(\.row) + hostOnly + connections.filter { !$0.onHost }.map(\.row)
    }

    private func row(
        _ kind: Row.Kind,
        title: String,
        hostState: String,
        canSignIn: Bool,
        notOnHostCaption: String = notOnHost
    ) -> Row {
        if hostState == "signed_in" {
            outcomes[kind] = nil
            return Row(id: kind, title: title, caption: Self.signedIn, tone: .neutral, action: nil)
        }
        switch outcomes[kind] {
        case .signedIn(let at) where now().timeIntervalSince(at) < Self.staleAfter:
            return Row(id: kind, title: title, caption: Self.signedIn, tone: .neutral, action: nil)
        case let .refused(text, tone, retry):
            return Row(id: kind, title: title, caption: text, tone: tone, action: retry && canSignIn ? Self.tryAgainTitle : nil)
        default:
            break
        }
        switch hostState {
        case "unknown":
            return Row(id: kind, title: title, caption: Self.notReported, tone: .neutral, action: nil)
        case "revoked", "error":
            return Row(id: kind, title: title, caption: Self.lostSignIn, tone: .warning, action: canSignIn ? Self.signInAgainTitle : nil)
        default:
            return Row(id: kind, title: title, caption: notOnHostCaption, tone: .neutral, action: canSignIn ? Self.signInTitle : nil)
        }
    }

    /// The sentence for a sign-in that ended without one (§2.4, §2.5), its
    /// tone, and whether Try Again shows.
    nonisolated static func signInRefusal(_ reason: String) -> (String, MobileSettingsModel.LineTone, Bool) {
        switch reason {
        case "dpop_unsupported":
            ("Google did not give the host a sign-in it can keep. Try again later.", .error, true)
        case "expired":
            ("The sign-in took too long. Try again.", .error, true)
        case "registration_unsupported":
            ("This server does not let a second host sign in. Its tools work on this Mac only.", .warning, false)
        case "denied":
            ("The sign-in was cancelled in the browser. Try again.", .error, true)
        case "identity_mismatch":
            ("The browser signed in a different account. Try again with this one.", .error, true)
        default:
            ("The host could not finish this sign-in. Try again.", .error, true)
        }
    }

    /// Sign In on the Host…, Sign In Again… or Try Again on a row.
    func signIn(_ kind: Row.Kind) async {
        guard !signInsOff, let streamer else { return }
        let args: [String]
        switch kind {
        case let .account(source, id): args = AlwaysOnHostCLI.signInArgs(provider: source, account: id)
        case .connection(let id): args = AlwaysOnHostCLI.signInArgs(connection: id)
        case .hostOnly: return
        }
        outcomes[kind] = nil
        signingIn = kind
        signInGeneration += 1
        let generation = signInGeneration
        present()
        let session: HubPairSession
        do {
            session = try await streamer.start(args)
        } catch {
            guard generation == signInGeneration, signingIn == kind else { return }
            signingIn = nil
            outcomes[kind] = .refused(MobileHubCLI.reason(error), tone: .error, retry: true)
            present()
            return
        }
        // Cancelled while the child started: it stops at once.
        guard generation == signInGeneration, signingIn == kind else {
            session.stop()
            return
        }
        signInStream = session
        var done: AOHStreamLine?
        for await text in session.lines {
            guard let line = AOHStreamLine.parse(text) else { continue }
            if line.event == "done" { done = line }
        }
        let failure = await session.failure()
        // Cancelled by the owner (and maybe started again): the row is not this stream's.
        guard generation == signInGeneration, signInStream != nil, signingIn == kind else { return }
        signInStream = nil
        signingIn = nil
        if let done, done.ok == true {
            outcomes[kind] = .signedIn(now())
        } else if let done {
            let (text, tone, retry) = Self.signInRefusal(done.reason ?? "")
            outcomes[kind] = .refused(text, tone: tone, retry: retry)
        } else {
            outcomes[kind] = .refused(failure ?? Self.signInRefusal("").0, tone: .error, retry: true)
        }
        present()
    }

    /// Cancel on the waiting line: the stream stops; the request expires on the host.
    func cancelSignIn() {
        signInGeneration += 1
        signInStream?.stop()
        signInStream = nil
        signingIn = nil
        present()
    }

    // MARK: - Link (§2.3)

    func openLink() {
        guard link == nil, !busy else { return }
        link = AlwaysOnHostLinkModel(streamer: streamer, relayMoveWarning: iCloud ? Self.iCloudLine : nil) { [weak self] in
            // The section shows the host while the sheet still says Linked.
            Task { await self?.reload() }
        }
    }

    /// The sheet closed: its stream stops; the next read shows the link.
    func linkDismissed() async {
        link?.cancel()
        link = nil
        await load(hubOn: hubOn, iCloud: iCloud)
    }

    // MARK: - Remove (§2.7)

    /// Remove (after its confirmation), or Retry after a failure or a restart.
    func remove() async {
        await runUnlink(AlwaysOnHostCLI.unlinkArgs)
    }

    /// It Is Gone for Good (after its confirmation), or Retry after its failure.
    func goneForGood(_ removed: RemovedHost) async {
        await runUnlink(AlwaysOnHostCLI.goneForGoodArgs(link: removed.id), goneForGoodID: removed.id)
    }

    /// Runs `aoh unlink`: Remove when `goneForGoodID` is nil, else It Is
    /// Gone for Good on that removed row. The child is not stopped when the
    /// window goes: the removal goes on in the daemon and the next read
    /// shows it.
    private func runUnlink(_ args: [String], goneForGoodID: String? = nil) async {
        guard !unlinkRunning, signingIn == nil, let streamer else { return }
        unlinkRunning = true
        // The live host's Remove state belongs to a Remove only: a removed
        // row's It Is Gone for Good leaves it as it is.
        if goneForGoodID == nil { diedWithout = nil }
        let firstLine = goneForGoodID == nil ? Self.stepLine("handback") : Self.goneForGoodRunning
        removalLines = [firstLine]
        showRemoval(.running(lines: removalLines, canRetry: false), goneForGoodID)
        let failedText: (String) -> String = goneForGoodID == nil ? Self.removeFailed : Self.goneForGoodFailed
        let session: HubPairSession
        do {
            session = try await streamer.start(args)
        } catch {
            unlinkRunning = false
            if goneForGoodID == nil { failureOwnsRecord = false }
            showRemoval(.failed(failedText(MobileHubCLI.reason(error))), goneForGoodID)
            return
        }
        removalStream = session
        present()
        var done: AOHStreamLine?
        for await text in session.lines {
            guard let line = AOHStreamLine.parse(text) else { continue }
            if line.event == "done" {
                done = line
            } else if let lines = Self.removalLines(after: line, lines: removalLines, firstLine: firstLine) {
                removalLines = lines
                showRemoval(.running(lines: lines, canRetry: false), goneForGoodID)
            }
        }
        let failure = await session.failure()
        removalStream = nil
        unlinkRunning = false
        if let done, done.ok == true {
            showRemoval(nil, goneForGoodID)
        } else if let done {
            if goneForGoodID == nil { failureOwnsRecord = true }
            showRemoval(.failed(failedText(Self.unlinkSentence(error: done.error ?? "", reason: done.reason ?? ""))), goneForGoodID)
        } else if goneForGoodID == nil {
            // The CLI died without a verdict: the daemon may go on with the
            // recorded removal, which the read shows as Removing… with Retry.
            // A read dropped as stale or cancelled leaves the verdict to the next shown one.
            removal = nil
            diedWithout = failedText(failure ?? "the removal stopped before it finished.")
        } else {
            showRemoval(.failed(failedText(failure ?? "the removal stopped before it finished.")), goneForGoodID)
        }
        await load(hubOn: hubOn, iCloud: iCloud)
    }

    private func showRemoval(_ shown: Removal?, _ goneForGoodID: String?) {
        if let goneForGoodID {
            goneForGood[goneForGoodID] = shown
        } else {
            removal = shown
        }
    }

    /// The Removing… lines after a progress event; nil for an event that changes nothing.
    nonisolated static func removalLines(after line: AOHStreamLine, lines: [String], firstLine: String) -> [String]? {
        switch line.event {
        case "step":
            return [line.step.map(stepLine) ?? firstLine]
        case "waiting":
            let until = line.until.flatMap(MobileHubCLI.date).map { " until \($0.formatted(date: .omitted, time: .shortened))" } ?? ""
            return [lines.first ?? firstLine, "Waiting for the always-on host\(until)."]
        case "waiting_relay":
            return ["Removing… waiting for the relay."]
        case "daemon_down":
            return ["Watchtower is not running here: the removal goes on when it starts."]
        case "error":
            let why = line.reason.map { MobileHubCLI.reason(CLIRunnerError.nonZeroExit(code: 1, stderr: $0)) } ?? ""
            return [lines.first ?? firstLine, "Trying again: \(why)"]
        default:
            return nil
        }
    }

    /// The sentence of a failed `aoh unlink` (its `error` class and `reason`).
    nonisolated static func unlinkSentence(error: String, reason: String) -> String {
        if !reason.isEmpty { return MobileHubCLI.reason(CLIRunnerError.nonZeroExit(code: 1, stderr: reason)) }
        switch error {
        case "not_linked": return "no host is linked."
        case "linking": return "the link is not finished yet."
        default: return "the removal failed (\(error))."
        }
    }

    /// The tab left the screen: a sign-in waiting for the browser stops
    /// (its request expires on the host); a removal goes on in the daemon.
    func disappeared() {
        if signingIn != nil { cancelSignIn() }
        // The sheet goes with the tab: its `aoh accept` child stops.
        link?.cancel()
        link = nil
    }
}
