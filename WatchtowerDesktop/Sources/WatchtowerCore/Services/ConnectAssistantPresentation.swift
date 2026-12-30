import Foundation

/// Whether the agent drives the browser itself or tells the customer each step (§5.2).
/// The raw value is `ai query --connect-mode`'s.
package enum ConnectAssistantMode: String, Equatable, Sendable {
    case browser
    case words
}

/// Why a run failed (§7, §8): every one offers **Retry** and **Set up by hand**.
package enum ConnectAssistantFailure: Equatable, Sendable {
    /// The agent stopped on its own; `reason` is its last words, if any.
    case agent(reason: String?)
    /// The harness's usage limit; the header's picker switches harness.
    case quota
    /// The harness CLI is not installed or does not start.
    case harnessMissing
    /// The customer did not finish a browser step within the run's wait.
    case timedOut
}

/// A step only the customer may press (§5.3, §5.4): the model cannot.
package enum ConnectAssistantConfirm: Equatable, Sendable {
    case slackPKCE
    /// The company Slack step updates an app the company already has:
    /// `changes` are the wizard's diff lines; `pkce` when one turns on PKCE.
    case slackUpdate(changes: [String], pkce: Bool)
    /// `clientID`: the Client ID the agent read (`connect_start` `own_client`).
    case ownGoogleClient(clientID: String)
    /// `server`: what turning it on runs or calls, as the row stores it.
    case quickConnection(name: String, server: ConnectAssistantServer)
    /// `services`: the services the setup publishes, by display name.
    case companyPublish(company: String, services: [String] = [])
    case companyReplace(company: String)
}

/// What a Quick Connection's `enable` turns on: the stdio command line it
/// runs, or the http server it calls.
package enum ConnectAssistantServer: Equatable, Sendable {
    case command(String)
    case url(String)
}

/// One state of the connect assistant panel (§7).
package enum ConnectAssistantState: Equatable, Sendable {
    /// Just opened: the invitation and **Start**.
    case empty
    /// The agent is working.
    case thinking
    /// The agent's turn ended and it waits on the customer's answer in the
    /// composer: no status line, the run can still be cancelled.
    case listening
    /// The agent waits on the customer in the browser; `step` is what they must do,
    /// e.g. "press Allow in Slack".
    case waiting(step: String)
    case failed(ConnectAssistantFailure)
    /// Another connect of this service runs elsewhere.
    case busy
    /// The secure field card; `label` is the agent's (≤ 80 characters, §5.3).
    /// `destination` is where the driver sends the value, fixed when the card
    /// opened (nil when it goes to a fixed place: the vendor or Watchtower).
    case secret(label: String, destination: String? = nil)
    case confirm(ConnectAssistantConfirm)
    /// `accounts` is the service's connected-account count after the run.
    case done(accounts: Int, noun: ConnectAssistantAccountNoun)
}

/// What one connected account of a service is called in the done line.
package enum ConnectAssistantAccountNoun: Sendable {
    case account, workspace, site

    package func counted(_ count: Int) -> String {
        let word = switch self {
        case .account: "account"
        case .workspace: "workspace"
        case .site: "site"
        }
        return "\(count) \(word)\(count == 1 ? "" : "s")"
    }
}

/// One line of the assistant's chat (fixture or live).
package struct ConnectAssistantLine: Equatable, Sendable {
    package enum Role: Sendable { case assistant, customer }

    package let role: Role
    package let text: String

    package init(_ role: Role, _ text: String) {
        self.role = role
        self.text = text
    }
}

/// Every string of the connect assistant panel (agent connect spec §7):
/// the header, the mode line, each state's status line, the secret and
/// confirm cards and the buttons.
package struct ConnectAssistantPresentation: Equatable, Sendable {
    package enum Action: Equatable, Sendable {
        case start, guideInWords, retry, setUpByHand, openIt, cancel

        package var title: String {
            switch self {
            case .start: "Start"
            case .guideInWords: "Guide me in words"
            case .retry: "Retry"
            case .setUpByHand: "Set up by hand"
            case .openIt: "Open it"
            case .cancel: "Cancel"
            }
        }
    }

    /// The status line under the chat: what is happening right now.
    package struct Status: Equatable, Sendable {
        package enum Kind: Sendable { case progress, problem, success }

        package let kind: Kind
        package let text: String
    }

    /// The secure field card (§5.3): its value goes to the Desktop flow, never to the chat.
    package struct SecretCard: Equatable, Sendable {
        package let label: String
        /// What to close before Send on a page that shows the secret (§10,
        /// "Pages that show a secret"), e.g. "Close Google's dialog, then Send."
        package var closeFirst: String?
        /// Where the value goes ("Sends it to imap.example.com:993 as …"),
        /// fixed when the card opened; nil when it goes to a fixed place.
        package var destination: String?
        package var placeholder = "Paste it here"
        package let footnote: String
        package var send = "Send"
        /// The card's dismiss: the agent hears `cancelled`.
        package var dismiss = "Don't send"
    }

    /// A step only the customer may press (§5.3).
    package struct ConfirmCard: Equatable, Sendable {
        package let question: String
        package let detail: String
        /// Exactly what the confirm applies to (the command, URL, Client ID
        /// or services), fixed when the card opened.
        package var subject: String?
        package let footnote: String
        package var confirm = "Confirm"
        package var cancel = Action.cancel.title
    }

    package enum Card: Equatable, Sendable {
        case secret(SecretCard)
        case confirm(ConfirmCard)
    }

    package let title: String
    package let harness: String
    package let modeLine: String
    /// The mode line's help: the v1 limits of the run (§10).
    package let helpText: String
    /// The agent tells each step instead of driving the browser.
    package let wordsOnly: Bool
    /// The assistant's opening line, shown above the chat until a run starts.
    package let intro: String?
    package private(set) var status: Status?
    package let card: Card?
    /// In order; the first is the panel's one prominent action.
    package let actions: [Action]
    package let composerPlaceholder: String

    package static let composerPlaceholder = "Ask a question…"
    package static let close = "Close the assistant"
    package static let switchHarness = "Switch the assistant"
    /// The panel's name for the connect services that are not a Connections service.
    package static let companyName = "your company"
    package static let ownGoogleProjectName = "your Google project"
    /// The overview's quiet links beside the agent buttons: today's path.
    package static let connectByHand = "Connect"
    package static let reconnectByHand = "Reconnect"

    /// - Parameters:
    ///   - service: the connector's display name ("Slack").
    ///   - secretKind: the secret card's `request_secret` kind, for its close-first line.
    package init(
        service: String,
        harness: ConnectHarness,
        mode: ConnectAssistantMode,
        state: ConnectAssistantState,
        secretKind: String? = nil
    ) {
        // A harness that cannot drive the browser is always in words.
        let words = mode == .words || harness.capability != .browser
        title = "Connect \(service)"
        self.harness = harness.name
        modeLine = Self.modeLine(words: words)
        helpText = Self.helpText(harness: harness, words: words)
        wordsOnly = words
        composerPlaceholder = Self.composerPlaceholder
        var intro: String?
        var status: Status?
        var card: Card?
        var actions: [Action] = []
        switch state {
        case .empty:
            if harness.capability == .browser {
                intro = "I'll connect \(service) with you. Start?"
                actions = words ? [.start, .setUpByHand] : [.start, .guideInWords, .setUpByHand]
            } else {
                intro = "I'll connect \(service) with you. "
                    + "\(harness.name) can't use your browser yet. I'll tell you each step and check it. Start?"
                actions = [.start, .setUpByHand]
            }
        case .thinking:
            status = Status(kind: .progress, text: "Working on it…")
            actions = [.cancel]
        case .listening:
            actions = [.cancel]
        case .waiting(let step):
            status = Status(kind: .progress, text: "Waiting for you to \(step)")
            actions = [.cancel]
        case .failed(let failure):
            status = Status(kind: .problem, text: Self.failure(failure, harness: harness, service: service))
            actions = [.retry, .setUpByHand]
        case .busy:
            status = Status(kind: .problem, text: "\(service) is already connecting in another window")
            actions = [.openIt]
        case let .secret(label, destination):
            card = .secret(SecretCard(label: label, closeFirst: words ? secretKind.flatMap(Self.closeFirst(kind:)) : nil,
                                      destination: destination.map(Self.secretDestination),
                                      footnote: Self.secretFootnote(harness)))
        case .confirm(let confirm):
            let (question, detail) = Self.confirm(confirm)
            card = .confirm(ConfirmCard(question: question, detail: detail, subject: Self.confirmSubject(confirm),
                                        footnote: "Only you can press this — \(harness.name) can't."))
        case let .done(accounts, noun):
            status = Status(kind: .success, text: "\(service) is connected — \(noun.counted(accounts))")
        }
        self.intro = intro
        self.status = status
        self.card = card
        self.actions = actions
    }

    package static func modeLine(words: Bool) -> String {
        words ? "I'll tell you each step" : "Using the browser in Watchtower"
    }

    /// Brings back the browser the customer hid.
    package static let showBrowser = "Show the browser"

    /// The line under **Start**: what it allows. `hosts` are the grant's, as the
    /// CLI names them; `chrome` when a Chrome profile's logins go along.
    package static func startLine(harness: ConnectHarness, hosts: [String], chrome: Bool) -> String {
        let sites = hosts.count > 1
            ? hosts.dropLast().joined(separator: ", ") + " and " + hosts[hosts.count - 1]
            : hosts.joined()
        let line = "Start lets \(harness.name) work on \(sites) in Watchtower's browser"
        return line + (chrome ? ", signed in with your Chrome logins. macOS may ask for your password." : ".")
    }

    /// The same panel while a sign-in is open in the run's browser. A card
    /// and a run that ended keep what they say.
    package func whileSigningIn() -> Self {
        guard card == nil, actions == [.cancel] else { return self }
        var panel = self
        panel.status = Status(kind: .progress, text: "Waiting for you to sign in")
        return panel
    }

    /// The secret card's footnote: the value never reaches the model (§5.3, §6).
    package static func secretFootnote(_ harness: ConnectHarness) -> String {
        "Goes straight to Watchtower — \(harness.name) doesn't see it"
    }

    /// The secret card's destination line: the host, URL or server the
    /// driver sends the value to, as it stood when the card opened.
    package static func secretDestination(_ destination: String) -> String {
        "Sends it to \(destination)"
    }

    /// A driver's destination (`secretDestination(kind:)`): a mail server.
    package static func mailDestination(host: String, port: Int, security: String, username: String) -> String {
        "\(host):\(port) (\(security)) as \(username)"
    }

    /// A CalDAV server.
    package static func calendarDestination(url: String, username: String) -> String {
        "\(url) as \(username)"
    }

    /// A Quick Connection's key: an http header or a stdio variable.
    package static func headerDestination(header: String, url: String) -> String {
        "the \(header) header of \(url)"
    }

    package static func variableDestination(variable: String, commandLine: String) -> String {
        "the \(variable) variable of \(commandLine)"
    }

    /// The secret card's "close it first" line, in words only: the page that
    /// shows the secret is in the customer's own browser. Watchtower's browser
    /// closes that page itself. nil for a secret no vendor page shows (a
    /// password, an address).
    package static func closeFirst(kind: String) -> String? {
        switch kind {
        case "google_client_secret": "Close Google's dialog, then Send."
        case "atlassian_client_secret": "Leave Atlassian's Settings page, then Send."
        case "slack_config_token": "Leave Slack's token page, then Send."
        default: nil
        }
    }

    /// The mode line's help text: what a run can and cannot enforce in v1
    /// (spec §10: the S2 prompt rule and "Pages that show a secret").
    package static func helpText(harness: ConnectHarness, words: Bool) -> String {
        let name = harness.name
        let secrets = "A secret you paste into the card goes straight to Watchtower; \(name) never gets it."
        guard !words else {
            return "\(name) tells you each step and checks it; you do the clicks in your browser. " + secrets
        }
        return "\(name) works in Watchtower's own browser, only on the sites this setup needs. While a secret card is "
            + "open the browser is yours: \(name) can't read the page, and the page closes before \(name) gets the "
            + "browser back. " + secrets
    }

    /// The entry points' agent buttons (§7): secondary, with the sparkles icon.
    package static func connectWith(_ harness: ConnectHarness) -> String { "Connect with \(harness.name)" }
    /// The Connect… menu's company entry (preflight F22).
    package static func setUpCompanyWith(_ harness: ConnectHarness) -> String {
        "Set up for my company with \(harness.name)"
    }
    /// The company setup wizard's header (#1149): the assistant on the wizard's draft.
    package static func setUpWith(_ harness: ConnectHarness) -> String { "Set up with \(harness.name)" }
    /// The onboarding Connect step's footnote: today's line, plus who walks
    /// the customer through the sign-ins when a harness is offered.
    package static func onboardingFootnote(_ harness: ConnectHarness?) -> String {
        guard let harness else { return "Everything stays on your Mac. Connect opens the same sheet as in Settings." }
        return "Everything stays on your Mac. \(harness.name) walks you through each sign-in; "
            + "Connect opens the same sheet as in Settings."
    }

    private static func failure(
        _ failure: ConnectAssistantFailure,
        harness: ConnectHarness,
        service: String
    ) -> String {
        switch failure {
        case .agent(let reason):
            guard let reason, !reason.isEmpty else { return "\(harness.name) stopped before \(service) was connected." }
            return "\(harness.name) stopped: \(reason)"
        case .quota:
            return "\(harness.name) has reached its usage limit. Retry later or switch the assistant above."
        case .harnessMissing:
            return "\(harness.name) isn't installed on this Mac. Switch the assistant above or set up by hand."
        case .timedOut:
            return "I stopped waiting after 15 minutes. Press Retry when you're ready."
        }
    }

    private static func confirm(_ confirm: ConnectAssistantConfirm) -> (String, String) {
        switch confirm {
        case .slackPKCE:
            ("Turn on PKCE for the Slack app?", "This can't be undone.")
        case let .slackUpdate(changes, pkce):
            (changes.isEmpty ? "No changes; adopt this app?" : "Update the company's Slack app?",
             slackUpdateDetail(changes, pkce: pkce))
        case .ownGoogleClient:
            ("Use your own Google project to sign in?", "Watchtower will trust the client you created.")
        case let .quickConnection(name, .command):
            ("Turn on the \(name) connection?",
             "Watchtower will run this command, and the assistant will be able to use its tools.")
        case let .quickConnection(name, .url):
            ("Turn on the \(name) connection?",
             "Watchtower will connect to this server, and the assistant will be able to use its tools.")
        case let .companyPublish(company, _):
            ("Publish the setup for \(company)?", "Everyone at \(company) will see the Slack app's new About text.")
        case .companyReplace(let company):
            ("Replace the stored setup for \(company)?", "Accounts on the old apps will need to sign in again.")
        }
    }

    /// The confirm card's subject line: exactly what the confirm applies to.
    private static func confirmSubject(_ confirm: ConnectAssistantConfirm) -> String? {
        switch confirm {
        case let .ownGoogleClient(clientID):
            "Client ID: \(clientID)"
        case let .quickConnection(_, .command(line)):
            "Runs: \(line)"
        case let .quickConnection(_, .url(url)):
            "Connects to: \(url)"
        case let .companyPublish(_, services) where !services.isEmpty:
            "Publishes: " + services.joined(separator: ", ")
        case .slackPKCE, .slackUpdate, .companyPublish, .companyReplace:
            nil
        }
    }

    /// "Add scopes: reactions:read. Turn on PKCE sign-in. PKCE can't be turned off again."
    private static func slackUpdateDetail(_ changes: [String], pkce: Bool) -> String {
        let lines = changes.isEmpty ? "Its settings already match Watchtower's." : changes.map { $0 + "." }.joined(separator: " ")
        return pkce ? lines + " PKCE can't be turned off again." : lines
    }
}
