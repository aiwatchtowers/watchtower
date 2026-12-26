import AppKit
import DesignKit
import SwiftUI
import WatchtowerInterface
@testable import WatchtowerDesktop

/// Always-on host Phase 1 UI spec (board #2903,
/// `docs/superpowers/specs/2026-12-13-aoh-phase1-ui-design.md`), design only: the
/// Always-on host section of Settings → Mobile, its link sheet, its accounts,
/// Quick Connections and removal, a target sent to the holder and the two
/// Inbox items from the host. Drawn with the design kit and the settings rows
/// `MobileSettingsView` uses. Static mock data; no production view or model is
/// used or changed.
enum AOHPhase1Mock {
    enum Frame: String, CaseIterable {
        case loading, error, empty
        case emptyICloud = "empty-icloud"
        case offLinked = "off-linked"
        case standby, holding, handback, busy, narrow
        case reasons1 = "reasons-1"
        case reasons2 = "reasons-2"
        case linkCode = "link-code"
        case linkConnecting = "link-connecting"
        case linkSAS = "link-sas"
        case linkDone = "link-done"
        case linkRefused = "link-refused"
        case accounts
        case accountsAway = "accounts-away"
        case signinWait = "signin-wait"
        case connections
        case removeConfirm = "remove-confirm"
        case removing, removed
        case removeError = "remove-error"
        case inboxUnknown = "inbox-unknown"
        case inboxConnection = "inbox-connection"

        var name: String { "aoh-\(rawValue)" }

        var size: NSSize {
            switch self {
            case .loading, .error: NSSize(width: 640, height: 140)
            case .narrow: NSSize(width: 380, height: 0)
            case .linkCode, .linkConnecting, .linkSAS, .linkDone, .linkRefused, .removeConfirm: NSSize(width: 380, height: 0)
            default: NSSize(width: 640, height: 0)
            }
        }
    }

    @MainActor static func screen(_ frame: Frame) -> AnyView {
        AnyView(content(frame)
            .padding(.horizontal, Spacing.large)
            .padding(.vertical, Spacing.medium)
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .detailBackground())
    }

    @MainActor @ViewBuilder
    private static func content(_ frame: Frame) -> some View {
        switch frame {
        case .loading:
            SettingsSection(title: Copy.section) {
                HStack(spacing: Spacing.regular) {
                    ProgressView().controlSize(.small)
                    Text(Copy.loading).foregroundStyle(.secondary)
                }
            }
        case .error:
            SettingsSection(title: Copy.section) {
                SettingRow(title: "The hub did not answer on its control socket.") {
                    Button("Retry") {}.buttonStyle(.kitSecondary)
                }
            }
        case .empty: EmptySection(iCloud: false)
        case .emptyICloud: EmptySection(iCloud: true)
        case .offLinked: OffLinkedSection()
        case .standby: LinkedSection(host: .standby)
        case .holding: LinkedSection(host: .holding)
        case .handback: LinkedSection(host: .handback, busy: true, details: false)
        case .busy: LinkedSection(host: .standby, busy: true, details: false)
        case .narrow: LinkedSection(host: .holding, reasons: [Reason.llmRefused, Reason.relay])
        case .reasons1:
            LinkedSection(host: .standby, reasons: [Reason.format, Reason.relay, Reason.clock, Reason.llmRefused, Reason.llmExpired],
                          details: false)
        case .reasons2:
            LinkedSection(host: .waiting, reasons: [Reason.needsRelay, Reason.unmapped, Reason.reseeding, Reason.suspected,
                                                    Reason.bgaiPaused], details: false)
        default: flowContent(frame)
        }
    }

    /// The link sheet, the accounts, removal and Inbox cards.
    @MainActor @ViewBuilder
    private static func flowContent(_ frame: Frame) -> some View {
        switch frame {
        case .linkCode, .linkConnecting, .linkSAS, .linkDone, .linkRefused: LinkSheet(step: frame)
        case .accounts: AccountsBlock(waiting: false)
        case .accountsAway: AccountsBlock(waiting: false, away: true)
        case .signinWait: AccountsBlock(waiting: true)
        case .connections: ConnectionsBlock()
        case .removeConfirm: RemoveConfirm()
        case .removing: RemovingSection()
        case .removed: RemovedSection(error: false)
        case .removeError: RemovedSection(error: true)
        case .inboxUnknown: InboxItem(kind: .unknown)
        case .inboxConnection: InboxItem(kind: .connection)
        default: EmptyView()
        }
    }

    // MARK: - Copy (spec §2–§4)

    enum Copy {
        static let section = "Always-on host"
        static let loading = "Checking the always-on host…"
        static let emptyTitle = "No always-on host"
        static let emptyCaption = "An always-on host keeps the briefing, the Inbox and the automations going while this Mac sleeps. "
            + "Phase 1 runs on a Raspberry Pi you set up yourself."
        static let linkHost = "Link a Host I Set Up…"
        static let piGuide = "How to set up a Raspberry Pi"
        static let iCloudLine = "Linking moves this Mac from iCloud to Relay: an always-on host works only over Relay. "
            + "iPhones linked over iCloud without Relay lose their connection until they subscribe."
        static let hostName = "Pi at home"
        static let hostDetail = "Raspberry Pi · linked 3 Dec · version 1.42.0"
        static let holdingLine = "This Mac is away or asleep: the host runs the briefing, the Inbox and the automations. "
            + "It hands everything back when this Mac returns."
        static let handbackLine = "Bringing back what the host did while this Mac was away."
        static let remove = "Remove Always-on Host…"
        static let aiTitle = "AI on the host"
        static let aiCaption = "Set it up in the host's console: an API key from your Console organization (recommended) or a plan sign-in."
        static let aiKey = "Uses an API key from your Console organization."
        static let aiPlan = "Uses a plan sign-in."
        static let aiWarning = "Background work on a plan login may be moved to usage credits or stopped by the provider; "
            + "an API key from your Console organization always works."
        static let aiGuide = "How to set it up"
        static let accountsTitle = "Accounts on the host"
        static let connectionsTitle = "Quick Connections on the host"
        static let signedIn = "Signed in on the host"
        static let notOnHost = "Not on the host: its changes wait here until it is"
        static let signIn = "Sign In on the Host…"
        static let accountsAway = "As of 14:05: the host is away. Sign-ins wait until it is back."
        static let offLine = "Mobile sync is off, so this Mac does not take the workspace back: the host keeps going on its own. "
            + "Turn Mobile sync on to bring it back, or remove the host."
    }

    struct Reason: Hashable {
        let text: String
        let tone: Color
        var action: String?

        static let format = Self(text: "The always-on host runs 1.40.0, update it. It does not take over until then.",
                                 tone: Tone.warning, action: "How to update")
        static let relay = Self(text: "The host has not reached the relay since 14:05.", tone: Tone.warning)
        static let clock = Self(text: "The host's clock is off, so it waits. Turn on time sync (NTP) on the host.",
                                tone: Tone.warning, action: "How to fix")
        static let llmRefused = Self(text: "The always-on host needs an API key.", tone: Tone.error, action: "How to add one")
        static let llmExpired = Self(
            text: "The AI sign-in on the always-on host expired. Sign in again in the host's console, or add an API key.",
            tone: Tone.error, action: "How to add one")
        static let needsRelay = Self(text: "The always-on host can't take over: this Mac's relay account refused the lease.",
                                     tone: Tone.error)
        static let unmapped = Self(text: "Changes for Slack · acme wait until it is signed in on the always-on host.",
                                   tone: Tone.warning)
        static let reseeding = Self(text: "Copying the workspace to the host again…", tone: .secondary)
        static let suspected = Self(
            text: "The host lost access to the workspace and is waiting. If you removed it, run watchtower aoh unlink on the host.",
            tone: Tone.warning)
        static let staleOff = Self(
            text: "As of 14:05, the host's last report: with Mobile sync off this Mac does not hear from it.",
            tone: Tone.warning)
        static let bgaiPaused = Self(
            text: "Background AI is paused on the host: it keeps syncing, the briefing waits. "
                + "Run watchtower ai background allow on the host.",
            tone: Tone.warning)
    }

    enum HostState {
        case standby, holding, handback, away, waiting, mobileOff, removing

        var chip: (String, Color)? {
            switch self {
            case .standby: ("Standby", Tone.status("gray"))
            case .holding: ("Keeping things going", Tone.success)
            case .handback: ("Handing back…", Tone.warning)
            case .away: ("Away", Tone.warning)
            case .waiting: ("Waiting", Tone.warning)
            case .mobileOff: ("Mobile sync off", Tone.status("gray"))
            case .removing: nil
            }
        }
    }

    // MARK: - Empty (§2.1)

    struct EmptySection: View {
        let iCloud: Bool

        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                SettingsSection(title: Copy.section) {
                    SettingRow(title: Copy.emptyTitle, caption: Copy.emptyCaption) { EmptyView() }
                    if iCloud {
                        Text(Copy.iCloudLine).font(.caption).foregroundStyle(Tone.warning)
                    }
                }
                HStack(spacing: Spacing.regular) {
                    Button(Copy.linkHost) {}.buttonStyle(.kitSecondary)
                    Button(Copy.piGuide) {}.buttonStyle(.kitQuiet)
                }
            }
        }
    }

    // MARK: - Linked (§2.1, §2.2, §2.6, §2.7)

    struct LinkedSection: View {
        let host: HostState
        var reasons: [Reason] = []
        var busy = false
        var details = true

        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                SettingsSection(title: Copy.section) {
                    HostRow(host: host, reasons: reasons, busy: busy, line: line)
                    if details {
                        AccountsList(waitingOn: nil)
                        ConnectionsList()
                        AIRow(route: host == .holding ? .plan : .key)
                    }
                }
                Button(Copy.remove) {}
                    .buttonStyle(.kitDestructive)
                    .disabled(busy)
            }
        }

        private var line: String? {
            switch host {
            case .holding: Copy.holdingLine
            case .handback: Copy.handbackLine
            default: nil
            }
        }
    }

    struct HostRow: View {
        let host: HostState
        var reasons: [Reason] = []
        var busy = false
        var line: String?
        var removingLines: [String] = []

        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                        lines
                        Spacer(minLength: Spacing.medium)
                        trailing
                    }
                    VStack(alignment: .leading, spacing: Spacing.small) {
                        lines
                        HStack(spacing: Spacing.regular) { trailing }
                    }
                }
                if line != nil || !reasons.isEmpty || !removingLines.isEmpty {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        if let line {
                            Text(line).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                        }
                        ForEach(removingLines, id: \.self) { text in
                            Text(text).font(.caption).foregroundStyle(.secondary)
                        }
                        ForEach(reasons, id: \.self) { reason in
                            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                                Text(reason.text)
                                    .font(.caption)
                                    .foregroundStyle(reason.tone)
                                    .fixedSize(horizontal: false, vertical: true)
                                if let action = reason.action {
                                    Button(action) {}.buttonStyle(.kitQuiet).controlSize(.small)
                                }
                            }
                        }
                    }
                }
            }
            .kitRow(isSelected: false)
        }

        private var lines: some View {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(Copy.hostName)
                Text(Copy.hostDetail).font(.caption).foregroundStyle(.secondary)
            }
        }

        @ViewBuilder private var trailing: some View {
            if busy { ProgressView().controlSize(.small) }
            if let (text, color) = host.chip {
                Chip(text: text, color: color)
            } else {
                HStack(spacing: Spacing.compact) {
                    ProgressView().controlSize(.small)
                    Text("Removing…").font(.caption).foregroundStyle(.secondary)
                }
            }
        }
    }

    /// The host's AI route as its heartbeat reports it (`llm_route`, spec §2.6).
    struct AIRow: View {
        enum Route { case key, plan, none }
        let route: Route

        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                SettingRow(title: Copy.aiTitle, caption: caption) {
                    Button(Copy.aiGuide) {}.buttonStyle(.kitQuiet)
                }
                if route == .plan {
                    Text(Copy.aiWarning).font(.caption).foregroundStyle(Tone.warning).fixedSize(horizontal: false, vertical: true)
                }
            }
        }

        private var caption: String {
            switch route {
            case .key: Copy.aiKey
            case .plan: Copy.aiPlan
            case .none: Copy.aiCaption
            }
        }
    }

    /// Mobile sync off while a host stays linked (spec §2.1, read through `aoh status --json`).
    struct OffLinkedSection: View {
        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                SettingsSection(title: Copy.section) {
                    HostRow(host: .mobileOff, reasons: [Reason.staleOff], line: Copy.offLine)
                }
                Button(Copy.remove) {}.buttonStyle(.kitDestructive)
            }
        }
    }

    // MARK: - Accounts and Quick Connections (§2.4, §2.5)

    struct Account: Hashable {
        enum State: Hashable { case signedIn, none, waiting, again, refused(String) }
        let name: String
        let state: State
    }

    struct AccountsList: View {
        /// The account whose sign-in waits for the browser.
        let waitingOn: String?
        /// The host is away: the list is its last report, sign-ins wait.
        var away = false

        var rows: [Account] {
            [
                Account(name: "Slack · acme", state: .signedIn),
                Account(name: "Google · owner@example.com", state: waitingOn == "Google · owner@example.com" ? .waiting : .again),
                Account(name: "Jira · acme", state: .none),
                Account(name: "Google · team@example.com",
                        state: .refused("Google did not give the host a sign-in it can keep. Try again later."))
            ]
        }

        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.compact) {
                Text(Copy.accountsTitle).font(.subheadline.weight(.semibold))
                if away {
                    Text(Copy.accountsAway).font(.caption).foregroundStyle(Tone.warning)
                }
                ForEach(rows, id: \.self) { AccountRow(account: $0) }
                    .disabled(away)
            }
        }
    }

    struct AccountRow: View {
        let account: Account

        var body: some View {
            switch account.state {
            case .signedIn:
                SettingRow(title: account.name, caption: Copy.signedIn) { EmptyView() }
            case .none:
                SettingRow(title: account.name, caption: Copy.notOnHost) {
                    Button(Copy.signIn) {}.buttonStyle(.kitSecondary)
                }
            case .waiting:
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(account.name)
                    SignInWaitLine(
                        line: "Waiting for the browser…",
                        hint: "Finish signing in in your browser. The host keeps the sign-in; this Mac keeps its own.",
                        cancelTitle: "Cancel") {}
                }
            case .again:
                SettingRow(title: account.name, caption: "The host lost this sign-in. Sign in again on the always-on host.",
                           captionTone: Tone.warning) {
                    Button("Sign In Again…") {}.buttonStyle(.kitSecondary)
                }
            case .refused(let sentence):
                SettingRow(title: account.name, caption: sentence, captionTone: Tone.error) {
                    Button("Try Again") {}.buttonStyle(.kitSecondary)
                }
            }
        }
    }

    struct ConnectionsList: View {
        var showAll = false

        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.compact) {
                Text(Copy.connectionsTitle).font(.subheadline.weight(.semibold))
                SettingRow(title: "Linear", caption: Copy.signedIn) {
                    Button("Remove") {}.buttonStyle(.kitDestructive)
                }
                SettingRow(title: "Notion", caption: "On this Mac only") {
                    Button(Copy.signIn) {}.buttonStyle(.kitSecondary)
                }
                if showAll {
                    SettingRow(title: "Acme Docs",
                               caption: "This server does not let a second host sign in. Its tools work on this Mac only.",
                               captionTone: Tone.warning) { EmptyView() }
                    SettingRow(title: "Sentry", caption: "The sign-in took too long. Try again.", captionTone: Tone.error) {
                        Button("Try Again") {}.buttonStyle(.kitSecondary)
                    }
                }
            }
        }
    }

    struct AccountsBlock: View {
        let waiting: Bool
        var away = false

        var body: some View {
            SettingsSection(title: Copy.section) {
                AccountsList(waitingOn: waiting ? "Google · owner@example.com" : nil, away: away)
            }
        }
    }

    struct ConnectionsBlock: View {
        var body: some View {
            SettingsSection(title: Copy.section) {
                ConnectionsList(showAll: true)
            }
        }
    }

    // MARK: - Link sheet (§2.3)

    struct LinkSheet: View {
        let step: Frame
        @State private var code = ""

        var body: some View {
            VStack(spacing: Spacing.medium) {
                content
            }
            .frame(minHeight: 280)
            .multilineTextAlignment(.center)
            .padding(Spacing.wide)
            .frame(width: 380)
        }

        @ViewBuilder private var content: some View {
            switch step {
            case .linkCode:
                header("Link an always-on host")
                Text("On the host, run watchtower aoh link. It prints a link code — type it here.").foregroundStyle(.secondary)
                TextField("Link code", text: $code).textFieldStyle(.kit).frame(width: 200)
                buttons {
                    Button("Cancel") {}.buttonStyle(.kitSecondary)
                    Button("Continue") {}.buttonStyle(.kitPrimary).disabled(true)
                }
            case .linkConnecting:
                header("Link an always-on host")
                HStack(spacing: Spacing.regular) {
                    ProgressView().controlSize(.small)
                    Text("Reaching the host…").foregroundStyle(.secondary)
                }
                buttons { Button("Cancel") {}.buttonStyle(.kitSecondary) }
            case .linkSAS:
                header("Link “\(Copy.hostName)”?")
                Text("Check that the host shows the same code.").foregroundStyle(.secondary)
                Text(Copy.iCloudLine).font(.caption).foregroundStyle(Tone.warning).fixedSize(horizontal: false, vertical: true)
                Text("4827").font(.largeTitle.weight(.semibold)).monospacedDigit().kerning(Spacing.small)
                buttons {
                    Button("Refuse") {}.buttonStyle(.kitSecondary)
                    Button("Link") {}.buttonStyle(.kitPrimary)
                }
            case .linkDone:
                header("Linked “\(Copy.hostName)”", tone: Tone.success)
                Text("The host copies the workspace now — its row shows when it is ready. "
                    + "Then allow background AI on the host: watchtower ai background allow.")
                    .foregroundStyle(.secondary)
                buttons { Button("Done") {}.buttonStyle(.kitPrimary) }
            default:
                header("The code was wrong or has expired.", tone: Tone.error)
                Text("Run watchtower aoh link on the host again.").foregroundStyle(.secondary)
                buttons {
                    Button("Try Again") {}.buttonStyle(.kitPrimary)
                    Button("Done") {}.buttonStyle(.kitSecondary)
                }
            }
        }

        private func header(_ text: String, tone: Color = .primary) -> some View {
            Text(text).font(.title3.weight(.semibold)).foregroundStyle(tone)
        }

        private func buttons<Content: View>(@ViewBuilder _ content: () -> Content) -> some View {
            HStack(spacing: Spacing.regular) { content() }.padding(.top, Spacing.regular)
        }
    }

    // MARK: - Removing (§2.7)

    /// The confirmation's words as the dialog shows them; the shot draws them
    /// in a sheet-sized panel because a system dialog does not render here.
    struct RemoveConfirm: View {
        var body: some View {
            VStack(spacing: Spacing.medium) {
                Text("Remove “\(Copy.hostName)” from the workspace?").font(.headline)
                Text("What it did while this Mac was away and sent to the relay is brought back first. "
                    + "Then it loses its access, its sign-ins and its key.")
                    .font(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                HStack(spacing: Spacing.regular) {
                    Button("Cancel") {}.buttonStyle(.kitSecondary)
                    Button("Remove") {}.buttonStyle(.kitDestructive)
                }
            }
            .multilineTextAlignment(.center)
            .padding(Spacing.wide)
            .frame(width: 380)
        }
    }

    struct RemovingSection: View {
        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                SettingsSection(title: Copy.section) {
                    HostRow(host: .removing, removingLines: [
                        "Bringing back what the host did…", "Waiting for the always-on host until 15:20."
                    ])
                }
                SettingsSection(title: Copy.section + " — the relay is down") {
                    HostRow(host: .removing, removingLines: ["Removing… waiting for the relay."])
                }
            }
        }
    }

    struct RemovedSection: View {
        let error: Bool

        var body: some View {
            SettingsSection(title: Copy.section) {
                if error {
                    SettingRow(title: "Couldn't remove the host: the relay refused the removal record.") {
                        Button("Retry") {}.buttonStyle(.kitSecondary)
                    }
                } else {
                    SettingRow(title: "Removed “\(Copy.hostName)”",
                               caption: "It erases its keys and sign-ins the next time it is online. If it never comes back "
                                   + "online, choose It Is Gone for Good; if it comes back without the removal, "
                                   + "run watchtower aoh unlink on it.") {
                        Button("It Is Gone for Good") {}.buttonStyle(.kitDestructive)
                    }
                    Text("“It Is Gone for Good” asks first: Delete the host's workspace copy on the relay now? "
                        + "Use this when the host is lost or broken; it will not get the removal notice.")
                        .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                }
            }
        }
    }

    // MARK: - Inbox items from the host (§4)

    struct InboxItem: View {
        enum Kind { case unknown, connection }
        let kind: Kind

        var body: some View {
            HStack(alignment: .top, spacing: Spacing.large) {
                listRow.frame(width: 240, alignment: .leading)
                pane
            }
        }

        private var title: String {
            kind == .unknown ? "Check: Slack post — Release notes" : "Linear is not signed in on the always-on host"
        }

        private var source: String { "ϟ Release notes · on the always-on host · 09:12" }

        private var listRow: some View {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                Circle().fill(Color.accentColor).frame(width: 7, height: 7)
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(title).font(.callout.weight(.semibold)).lineLimit(1)
                    Text(source).font(.caption).foregroundStyle(.secondary).lineLimit(1)
                }
            }
            .padding(.vertical, Spacing.small)
            .kitRow(isSelected: true)
        }

        private var pane: some View {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                Text(title).font(.headline)
                Text(source).font(.caption).foregroundStyle(.secondary)
                if kind == .unknown {
                    Text("Watchtower could not tell whether this was sent — check and mark it.")
                    Text("#release in acme").font(.caption).foregroundStyle(.secondary)
                } else {
                    Text("Release notes ran on the always-on host and could not reach Linear.")
                }
                HStack(spacing: Spacing.regular) {
                    if kind != .unknown {
                        Button("Sign In on the Always-on Host") {}.buttonStyle(.kitPrimary)
                    }
                    Button("Done") {}.buttonStyle(.kitSecondary)
                    Button("Dismiss") {}.buttonStyle(.kitSecondary)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}

enum AOHPhase1MockShotFixtures {
    static var shots: [DesignShot] {
        AOHPhase1Mock.Frame.allCases.map { frame in
            DesignShot(name: frame.name, size: frame.size) { AOHPhase1Mock.screen(frame) }
        }
    }
}
