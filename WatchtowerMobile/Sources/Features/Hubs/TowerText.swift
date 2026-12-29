import Foundation
import WatchtowerSync

/// The phone's word for a hub (#1783): a **tower** — a Mac running the
/// Watchtower app or a server running the headless hub. Every screen says
/// the hub's name where it has one ("Acme Mac is asleep") and "your tower"
/// where it has none. The only "Mac" left on screen lives in this file: the
/// steps that point into the Mac app's menus (shown only for a Mac hub,
/// `TowerHost`), the Inbox's lines about what only that app does
/// (`InboxMacText`) and the pairing line that explains the word once.
/// `TowerWordGuardTests` fails on a new "Mac" anywhere else.
enum TowerText {
    static let word = "tower"
    static let plural = "towers"
    static let title = "Tower"
    static let pluralTitle = "Towers"

    /// The hub's name in a sentence, "your tower" when it has none yet.
    static func name(_ hubName: String) -> String { hubName.isEmpty ? "your tower" : hubName }
    /// The same at the start of a sentence: "Your tower" when it has no name.
    static func sentenceName(_ hubName: String) -> String { hubName.isEmpty ? "Your tower" : hubName }
    /// A label on its own (a row, a chip): "Tower" when it has no name.
    static func label(_ hubName: String) -> String { hubName.isEmpty ? title : hubName }
}

/// Why this phone's stored `device_grant` record did not read (#2574): what it may do is unknown, so screens say so
/// instead of "not allowed" (which sends the owner to allow what is already allowed).
enum GrantProblem: Equatable {
    /// The keybox did not open, or its grant did not decode.
    case unreadable
    /// The tower writes a newer envelope format than this build opens: only updating the app helps.
    case newerFormat

    /// The screens' line, naming the hub (`HeartbeatPayload.macName`; "your tower" without one).
    func text(_ hubName: String) -> String {
        switch self {
        case .unreadable: "Couldn't read this phone's permissions from \(TowerText.name(hubName))."
        case .newerFormat: SettingsViewModel.newerFormatNotice
        }
    }
}

/// Pairing (Welcome, Scan, The tower doesn't show up): the phone does not
/// know yet what it links to, so these say once what a tower is and give the
/// step for both kinds.
enum PairingText {
    /// The one explanation of the word.
    static let explainer = "your Mac or server running Watchtower"
    static let welcomeTagline = "Asks, sessions, the board and your meetings from your tower — \(explainer)."
    static let welcomeSteps = "On a Mac: Settings → Mobile → Use Watchtower on iPhone.\nOn a server: watchtower hub pair."
    static let scanButton = "Scan the code on your tower"
    static let notShowingLink = "The tower doesn't show up"

    static let macTitle = "On a Mac"
    static let macChecklist = [
        "Watchtower is open on the Mac",
        "Settings → Mobile is on",
        "The Mac is awake",
        "It is a signed build",
        "iCloud is on"
    ]
    static let macFooter = "Then choose Use Watchtower on iPhone in Settings → Mobile on the Mac, and scan the code it shows."
    static let serverTitle = "On a server"
    static let serverChecklist = [
        "The Watchtower service is running",
        "This iPhone has Relay"
    ]
    static let serverFooter = "Then run watchtower hub pair in a terminal on it, and scan the code it prints."
}

/// The Deleted card's line for a Mac the deletion could not tell: the way out is a step in the Mac app.
enum UntoldMacText {
    static func line(_ name: String) -> String { "\(name) wasn't told — remove this iPhone in Watchtower on that Mac." }
}

/// What runs the hub, as far as its instructions go (#1783): the Watchtower
/// app's menus exist only on a Mac; a server takes the same answers through
/// `watchtower hub allow`. An older hub that sends no kind is a Mac; a kind
/// this build does not know is not (`HeartbeatPayload.isMac`). Before the
/// first heartbeat the phone reads a Mac, today's wording.
enum TowerHost: Equatable {
    case mac
    /// `device` is this iPhone's id as `watchtower hub phones` lists it (its grant's device id), nil before the
    /// tower's grant reached the phone.
    case server(device: String?)

    init(_ heartbeat: HeartbeatPayload?, device: String?) {
        self = heartbeat?.isMac ?? true ? .mac : .server(device: device?.uppercased())
    }

    /// The command a server tower runs to give this phone `grant`, with this iPhone's real id when the phone
    /// has it; without it, where to find the id.
    static func allowCommand(_ grant: String, device: String?) -> String {
        guard let device, !device.isEmpty else {
            return "watchtower hub phones (find this iPhone's id), then watchtower hub allow <id> \(grant)"
        }
        return "watchtower hub allow \(device) \(grant)"
    }

    /// The typing hint while the grant is missing.
    var typingWait: String {
        switch self {
        case .mac: "Waiting for your Mac to allow typing: Watchtower → Settings → Mobile → Allow…"
        case let .server(device):
            "Waiting for your tower to allow typing. On it, run:\n\(Self.allowCommand("typing", device: device))"
        }
    }

    /// The permission card's hint while the grant is missing.
    var permissionsWait: String {
        switch self {
        case .mac: "Allow answering permission prompts on the Mac: Watchtower → Settings → Mobile → Allow…"
        case let .server(device):
            "Allow answering permission prompts on your tower. On it, run:\n\(Self.allowCommand("permissions", device: device))"
        }
    }

    /// Settings' Starting sessions caption while it is not allowed.
    var startSessionsAllow: String {
        switch self {
        case .mac: "Allow it on your Mac: Watchtower → Settings → Mobile, after typing"
        case let .server(device):
            "Allow it on your tower, after typing:\n\(Self.allowCommand("start_sessions", device: device))"
        }
    }

    /// The start sheet's window switch: only a Mac has a window to bring forward.
    var bringForwardTitle: String? {
        switch self {
        case .mac: "Bring the window forward on the Mac"
        case .server: nil
        }
    }

    /// The automation start form's footer (#2683).
    var startFormFooter: String {
        switch self {
        case .mac: "Runs on your Mac. You'll get a notice when it ends."
        case .server: "Runs on your tower. You'll get a notice when it ends."
        }
    }

    /// A workbench automation whose start form did not fit the hub's record (`form_on_mac`).
    var startFormOnTower: String {
        switch self {
        case .mac: "Run this automation from the Mac"
        case .server: "Run this automation on your tower"
        }
    }

    /// Why this phone may not start a session or run an automation: `what` is "start sessions" or "run automations".
    func notAllowed(_ what: String) -> String {
        switch self {
        case .mac:
            "Your Mac has not allowed this phone to \(what). "
                + "On the Mac: Watchtower → Settings → Mobile → allow typing, then starting sessions."
        case let .server(device):
            "Your tower has not allowed this phone to \(what). On it, run:\n"
                + Self.allowCommand("typing", device: device) + "\n" + Self.allowCommand("start_sessions", device: device)
        }
    }
}

/// The Chats tab's lines that name the hub (iPhone chat spec §6.1, mockups 1a–1j): the spec's own copy on a Mac
/// hub, "your tower" on a server (#1783). Lines that never name the hub live in the chat models.
enum ChatText {
    /// The agent browser's sign-in card (#3215): that browser runs only in the Mac app, so the line says Mac for
    /// every hub.
    static let browserSignin = "Sign in on your Mac"

    static func updateTitle(_ host: TowerHost) -> String {
        host == .mac ? "Update Watchtower on your Mac" : "Update Watchtower on your tower"
    }

    static func updateLine(_ host: TowerHost) -> String {
        host == .mac ? "This Mac's Watchtower is too old for chat on the phone." : "This tower's Watchtower is too old for chat on the phone."
    }

    /// Only a Mac hub runs over iCloud: a server is on Relay or nowhere.
    static let relayLine = "This Mac talks to your phone through iCloud. Chat needs Relay, which streams the answer as it is written."
    static let macAllowLine = "On the Mac: Settings → Mobile → this phone → allow Chat."
    /// The phone's chat copy (`chat-copy.sqlite`) did not open: the tab still works, in memory.
    static let copyUnavailableLine =
        "Saved chats are off on this phone — chats can't be read offline and an unsent message won't survive a restart."

    static func unavailableLine(_ host: TowerHost) -> String {
        host == .mac
            ? "Watchtower on your Mac could not start chat. Restart Watchtower there to try again."
            : "Watchtower on your tower could not start chat. Restart the Watchtower service there to try again."
    }

    static func loading(_ host: TowerHost) -> String {
        host == .mac ? "Getting your chats from the Mac…" : "Getting your chats from your tower…"
    }

    static func readFailed(_ host: TowerHost) -> String {
        host == .mac ? "The Mac could not read its chats." : "Your tower could not read its chats."
    }

    static func emptyLine(_ host: TowerHost) -> String {
        let who = host == .mac ? "Your Mac" : "Your tower"
        return "Ask anything about your Slack, mail, Jira, meetings and work. \(who) answers with everything it knows."
    }

    static func asleep(_ host: TowerHost) -> String {
        "\(host == .mac ? "Your Mac" : "Your tower") is asleep. You can read chats; sending works when it wakes."
    }

    static func offline(_ host: TowerHost) -> String {
        "\(host == .mac ? "Your Mac" : "Your tower") is offline. You can read chats; sending works when it is back."
    }

    static func searching(_ host: TowerHost) -> String {
        host == .mac ? "Searching on your Mac…" : "Searching on your tower…"
    }

    static func searchNeedsHub(_ host: TowerHost) -> String {
        host == .mac ? "Searching messages needs your Mac" : "Searching messages needs your tower"
    }

    static func noAnswer(_ host: TowerHost) -> String {
        host == .mac ? "The Mac did not answer" : "Your tower did not answer"
    }

    // MARK: The conversation (mockups 2a–2i, 3b)

    /// Mockup 2f: the Mac app runs this turn; a server never does.
    static func answeringElsewhere(_ host: TowerHost) -> String {
        host == .mac ? "Answering on your Mac — you can watch here." : "Answering on your tower — you can watch here."
    }

    /// Mockup 2g.
    static func opening(_ host: TowerHost) -> String {
        host == .mac ? "Opening the chat on your Mac…" : "Opening the chat on your tower…"
    }

    /// Mockup 2e: the composer is off while the hub sleeps.
    static func asleepSending(_ host: TowerHost) -> String {
        "\(host == .mac ? "Your Mac" : "Your tower") is asleep — sending works when it wakes."
    }

    static func offlineSending(_ host: TowerHost) -> String {
        "\(host == .mac ? "Your Mac" : "Your tower") is offline — sending works when it is back."
    }

    static let relayUnreachableSending = "Relay isn't answering — sending works when it is back."

    /// Mockup 2e's note: a chat the phone never held, read while the hub sleeps.
    static func neverLoaded(_ host: TowerHost) -> String {
        host == .mac
            ? "Open this chat once while your Mac is awake to read it here"
            : "Open this chat once while your tower is awake to read it here"
    }

    /// Under a send whose echo is late and that may already be on the hub (it is never sent twice).
    static func waitingForHub(_ host: TowerHost) -> String { host == .mac ? "Waiting for your Mac…" : "Waiting for your tower…" }

    /// Mockup 2h.
    static func newChatTitle(_ host: TowerHost) -> String { host == .mac ? "Ask your Mac" : "Ask your tower" }

    /// What the phone's chat cannot do (project editing, artifact comments, files by path): the app there does.
    static func onlyOnTower(_ host: TowerHost) -> String {
        host == .mac ? "This works in Watchtower on your Mac." : "This works in Watchtower on your tower."
    }

    /// A page or a search whose record did not come within the patience.
    static func noAnswerRetry(_ host: TowerHost) -> String { "\(noAnswer(host)). Try again." }

    /// Mockup 2c without the `permissions` grant.
    static func approveElsewhere(_ host: TowerHost) -> String { host == .mac ? "Approve on the Mac" : "Approve on your tower" }

    /// A failed action's Retry without the `permissions` grant or on an older hub (mobile Inbox spec §12.9).
    static func retryElsewhere(_ host: TowerHost) -> String { host == .mac ? "Retry on the Mac" : "Retry on your tower" }

    /// An unknown-outcome call's Dismiss without the grant or on an older hub (§12.9).
    static func dismissElsewhere(_ host: TowerHost) -> String { host == .mac ? "Dismiss on the Mac" : "Dismiss on your tower" }

    /// A Retry or Dismiss whose hub stopped mid-way (`outcome_unknown`): never sent again (§12.9).
    static func didntConfirm(_ host: TowerHost) -> String {
        host == .mac ? "Didn't confirm — check on the Mac." : "Didn't confirm — check on your tower."
    }

    /// An artifact the feed cap cut (spec §4.6).
    static func openToSeeAll(_ host: TowerHost) -> String {
        host == .mac ? "Too long for the phone. Open it on your Mac." : "Too long for the phone. Open it on your tower."
    }
}

/// The Inbox's lines that send the owner to the hub: "the Mac" on a Mac hub, "your tower" on a server (#1783).
enum InboxTowerText {
    /// A brief History day the phone cannot open: past the 7 the hub keeps, or its record missing.
    static func openOnTower(_ host: TowerHost) -> String {
        host == .mac ? "Open on the Mac" : "Open on your tower"
    }
}

/// Settings → Notifications' lines that send the owner to the tower: the Mac app's own screen on a Mac hub; a server
/// shows no notifications of its own, so it only says the rest is not set here.
enum NotificationsTowerText {
    /// A category drill-in's footer while its switches are editable.
    static func categoryFooter(_ host: TowerHost) -> String {
        host == .mac
            ? "Where these show on the Mac is set in Watchtower on the Mac."
            : "Only the iPhone's side is set here."
    }
}

/// The Watchman limits on the phone are read-only.
enum WatchmanLimitsText {
    static let footer = "Built-in: main, releases, messages to people. Remove on the Mac."
}

/// The Watchman segment's and Project setup's lines that name the tower (orchestrator spec §5): the spec's own copy
/// on a Mac hub, "your tower" on a server (#1783).
enum WatchmanTowerText {
    /// A message queued while the tower is away.
    static func waiting(_ host: TowerHost) -> String {
        host == .mac ? "Waiting for your Mac — sent when it wakes" : "Waiting for your tower — sent when it is back"
    }

    /// Project setup's read-only parts: where they change (the Watchman chat that could change them went with #3058).
    static func readOnly(_ host: TowerHost) -> String {
        host == .mac ? "Change it on the Mac" : "Change it on your tower"
    }

    /// The setup record was cut to fit the phone.
    static func truncated(_ host: TowerHost) -> String {
        host == .mac
            ? "Part of this setup did not fit on the phone. The Mac shows all of it."
            : "Part of this setup did not fit on the phone. Your tower shows all of it."
    }
}

/// The always-on host's lines (AOH Phase 1 UI spec §5, Task 31): the switcher chip's line, the hub list's line, the
/// Inbox's status lines, the Chats sentence and the removed host's entry. The host is never called a Mac or a tower:
/// it keeps the workspace going while the tower (the primary) is away.
extension TowerText {
    static let aohKeepingLine = "Always-on host is keeping things going"
    /// "The always-on host is away · last seen 25 min ago".
    static func aohAwayLine(lastSeen: Date, now: Date) -> String {
        "The always-on host is away · last seen \(LastSeen.phrase(lastSeen, now: now))"
    }
    static let aohNeedsYou = "The always-on host needs you"
    static let aohCatchingUp = "The always-on host is catching up"

    /// The "needs you" second line of each `aoh_reason` the owner acts on, and of the host's `background_ai`
    /// paused (spec §5.1). `reseeding` is not one: it is the catching-up line.
    static let aohReasonLines: [String: String] = [
        "llm_route_refused": "It needs an API key",
        "llm_login_expired": "Its AI sign-in expired",
        "clock_unsynced": "Its clock is off",
        "format_mismatch": "It needs an update",
        "account_unmapped": "An account waits for a sign-in on it",
        "needs_relay": "Its relay account refused it",
        "removed_suspected": "It lost access to the workspace"
    ]
    static let aohBackgroundAIPaused = "Its background AI is paused"

    /// The hub list's line under the workspace's tower: "Always-on host: Pi at home · keeping things going".
    static func aohListLine(hostName: String, holds: Bool) -> String {
        "Always-on host: \(hostName) · \(holds ? "keeping things going" : "standby")"
    }

    /// The Inbox's status lines (spec §5.2).
    static let aohReseeding = "The always-on host is catching up — new items may come in late."
    static let aohWaitingForKey = "Newer items are waiting for the always-on host."

    /// Appended to the Chats tab's away line while the host holds the lease (spec §5.3).
    static let aohChatsSentence = "The always-on host keeps the Inbox and the briefing going."

    /// The removed host's entry (spec §5.4).
    static let aohRemoved = "Removed from the workspace"
}

/// The Inbox's lines that point into the Mac app (quiet start spec §1.4, §1.8): only it sets the Inbox up and lists
/// every folded message, whichever tower the phone reads.
enum InboxMacText {
    static let setupTitle = "Set up the Inbox on your Mac"

    /// The open folded group's last line: the folded items past the rows the tower sent.
    static func moreFolded(_ count: Int) -> String {
        "\(count) more on your Mac"
    }
}
