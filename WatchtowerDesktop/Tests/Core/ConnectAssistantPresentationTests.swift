import Testing
@testable import WatchtowerCore
import WatchtowerTestSupport

@Suite("ConnectAssistantPresentation")
@MainActor
struct ConnectAssistantPresentationTests {
    private typealias Pres = ConnectAssistantPresentation

    /// The catalog's rows (`ai_models_capabilities.json`): Claude drives the
    /// browser, Codex guides in words.
    private let claude = ConnectHarness.fixture("claude")
    private let codex = ConnectHarness.fixture("codex")
    /// A browser harness named Codex: the mode line once a second harness
    /// drives the browser.
    private let codexBrowser = ConnectHarness(id: "codex", name: "Codex", capability: .browser)

    private func slack(
        _ state: ConnectAssistantState,
        harness: ConnectHarness? = nil,
        mode: ConnectAssistantMode = .browser
    ) -> Pres {
        Pres(service: "Slack", harness: harness ?? claude, mode: mode, state: state)
    }

    @Test("the header names the harness; the mode line says whose browser, or words")
    func header() {
        #expect(slack(.empty).title == "Connect Slack")
        #expect(slack(.empty).harness == "Claude")
        #expect(slack(.empty).modeLine == "Using the browser in Watchtower")
        #expect(slack(.empty, harness: codexBrowser).modeLine == "Using the browser in Watchtower")
        #expect(slack(.empty, mode: .words).modeLine == "I'll tell you each step")
        #expect(slack(.empty, harness: codex).modeLine == "I'll tell you each step")
        #expect(slack(.empty).composerPlaceholder == "Ask a question…")
    }

    @Test("empty invites to start; browser mode also offers words; by hand is always there")
    func empty() {
        let browser = slack(.empty)
        #expect(browser.intro == "I'll connect Slack with you. Start?")
        #expect(browser.actions == [.start, .guideInWords, .setUpByHand])
        #expect(browser.actions.map(\.title) == ["Start", "Guide me in words", "Set up by hand"])
        #expect(browser.status == nil && browser.card == nil)
        #expect(slack(.empty, mode: .words).actions == [.start, .setUpByHand])
    }

    @Test("narrow scope: no browser, words only, and the panel says why")
    func narrow() {
        let words = slack(.empty, harness: codex)
        #expect(words.intro == "I'll connect Slack with you. Codex can't use your browser yet. "
            + "I'll tell you each step and check it. Start?")
    }

    @Test("loading: working, or waiting for the customer in the browser, with Cancel")
    func loading() {
        #expect(slack(.thinking).status == .init(kind: .progress, text: "Working on it…"))
        let waiting = slack(.waiting(step: "press Allow in Slack"))
        #expect(waiting.status == .init(kind: .progress, text: "Waiting for you to press Allow in Slack"))
        #expect(waiting.actions.map(\.title) == ["Cancel"])
    }

    @Test("listening: the agent waits on the composer, no status line, Cancel stays")
    func listening() {
        let listening = slack(.listening)
        #expect(listening.status == nil && listening.card == nil && listening.intro == nil)
        #expect(listening.actions.map(\.title) == ["Cancel"])
    }

    @Test("every failure offers Retry and Set up by hand")
    func failed() {
        let quota = slack(.failed(.quota))
        #expect(quota.status == .init(kind: .problem,
                                      text: "Claude has reached its usage limit. Retry later or switch the assistant above."))
        #expect(quota.actions.map(\.title) == ["Retry", "Set up by hand"])
        #expect(slack(.failed(.agent(reason: nil))).status?.text == "Claude stopped before Slack was connected.")
        #expect(slack(.failed(.agent(reason: "the page didn't load."))).status?.text
            == "Claude stopped: the page didn't load.")
        #expect(slack(.failed(.harnessMissing), harness: codex).status?.text
            == "Codex isn't installed on this Mac. Switch the assistant above or set up by hand.")
    }

    @Test("a run that waited too long says so and offers Retry")
    func testTimedOutCopy() {
        let timedOut = slack(.failed(.timedOut))
        #expect(timedOut.status == .init(kind: .problem,
                                         text: "I stopped waiting after 15 minutes. Press Retry when you're ready."))
        #expect(timedOut.actions == [.retry, .setUpByHand])
    }

    @Test("busy points at the other window")
    func busy() {
        let busy = slack(.busy)
        #expect(busy.status?.text == "Slack is already connecting in another window")
        #expect(busy.actions.map(\.title) == ["Open it"])
    }

    @Test("the secret card says the harness never sees the value")
    func secret() {
        guard case .secret(let card) = slack(.secret(label: "Slack configuration token")).card
        else { Issue.record("no secret card"); return }
        #expect(card.label == "Slack configuration token")
        #expect(card.placeholder == "Paste it here")
        #expect(card.footnote == "Goes straight to Watchtower — Claude doesn't see it")
        #expect(card.send == "Send")
        #expect(Pres.secretFootnote(codex) == "Goes straight to Watchtower — Codex doesn't see it")
    }

    @Test("in words the secret card asks to close the vendor's page first; Watchtower's browser closes it itself")
    func testSecretCardAsksToCloseFirst() {
        func card(_ kind: String?, _ mode: ConnectAssistantMode = .words) -> Pres.SecretCard? {
            guard case .secret(let card) = Pres(service: "Acme", harness: claude, mode: mode,
                                                state: .secret(label: "Client secret"), secretKind: kind).card
            else { return nil }
            return card
        }
        #expect(card("google_client_secret")?.closeFirst == "Close Google's dialog, then Send.")
        #expect(card("atlassian_client_secret")?.closeFirst == "Leave Atlassian's Settings page, then Send.")
        #expect(card("slack_config_token")?.closeFirst == "Leave Slack's token page, then Send.")
        #expect(card("imap_password")?.closeFirst == nil)
        for kind in ["google_client_secret", "atlassian_client_secret", "slack_config_token"] {
            #expect(card(kind, .browser) != nil)
            #expect(card(kind, .browser)?.closeFirst == nil)
        }
        #expect(card(nil)?.closeFirst == nil)
        #expect(card(nil)?.dismiss == "Don't send")
    }

    @Test("the line under Start names the sites and, with a Chrome profile, its logins")
    func startLine() {
        func line(_ hosts: [String], chrome: Bool = true, _ harness: ConnectHarness? = nil) -> String {
            Pres.startLine(harness: harness ?? claude, hosts: hosts, chrome: chrome)
        }
        let logins = ", signed in with your Chrome logins. macOS may ask for your password."
        #expect(line(["a.example.com"]) == "Start lets Claude work on a.example.com in Watchtower's browser" + logins)
        #expect(line(["a.example.com", "b.example.com"], codexBrowser)
            == "Start lets Codex work on a.example.com and b.example.com in Watchtower's browser" + logins)
        #expect(line(["a", "b", "c", "d", "e", "f"].map { $0 + ".example.com" })
            == "Start lets Claude work on a.example.com, b.example.com, c.example.com, d.example.com, "
            + "e.example.com and f.example.com in Watchtower's browser" + logins)
        #expect(line(["a.example.com"], chrome: false) == "Start lets Claude work on a.example.com in Watchtower's browser.")
    }

    @Test("a sign-in in the browser is what the panel waits for; a card and an ended run keep their words")
    func signingIn() {
        for state in [ConnectAssistantState.thinking, .waiting(step: "press Allow in Slack"), .listening] {
            let panel = slack(state).whileSigningIn()
            #expect(panel.status == Pres.Status(kind: .progress, text: "Waiting for you to sign in"))
            #expect(panel.actions == [.cancel])
        }
        for state in [ConnectAssistantState.empty, .secret(label: "Token"), .failed(.quota),
                      .done(accounts: 1, noun: .account)] {
            #expect(slack(state).whileSigningIn().status == slack(state).status)
        }
    }

    @Test("nothing of the Chrome extension's guide is left")
    func noGuide() {
        let states: [ConnectAssistantState] = [
            .empty, .thinking, .listening, .waiting(step: "press Allow"), .secret(label: "Token"), .busy, .failed(.quota),
            .done(accounts: 1, noun: .account)
        ]
        for mode in [ConnectAssistantMode.browser, .words] {
            for state in states {
                let panel = slack(state, mode: mode)
                let said = ([panel.modeLine, panel.helpText, panel.intro, panel.status?.text].compactMap { $0 }
                    + panel.actions.map(\.title)).joined(separator: "\n")
                for gone in ["Check again", "Continue without the browser", "extension"] {
                    #expect(!said.localizedCaseInsensitiveContains(gone))
                }
            }
        }
    }

    @Test("the help text says who can read the page")
    func testHelpTextNamesV1Limit() {
        let browser = slack(.empty).helpText
        #expect(browser == "Claude works in Watchtower's own browser, only on the sites this setup needs. "
            + "While a secret card is open the browser is yours: Claude can't read the page, "
            + "and the page closes before Claude gets the browser back. "
            + "A secret you paste into the card goes straight to Watchtower; "
            + "Claude never gets it.")
        let words = slack(.empty, harness: codex).helpText
        #expect(words == "Codex tells you each step and checks it; you do the clicks in your browser. "
            + "A secret you paste into the card goes straight to Watchtower; Codex never gets it.")
    }

    @Test("the entry points' agent buttons name the harness; today's path is the quiet link")
    func agentButtons() {
        #expect(Pres.connectWith(claude) == "Connect with Claude")
        #expect(Pres.setUpCompanyWith(claude) == "Set up for my company with Claude")
        #expect([Pres.connectByHand, Pres.reconnectByHand] == ["Connect", "Reconnect"])
        #expect([Pres.companyName, Pres.ownGoogleProjectName] == ["your company", "your Google project"])
        #expect(Pres(service: Pres.companyName, harness: claude, mode: .browser, state: .empty).title
            == "Connect your company")
    }

    @Test("the onboarding footnote names the harness only when one is offered")
    func onboardingFootnote() {
        #expect(Pres.onboardingFootnote(nil)
            == "Everything stays on your Mac. Connect opens the same sheet as in Settings.")
        #expect(Pres.onboardingFootnote(claude)
            == "Everything stays on your Mac. Claude walks you through each sign-in; "
            + "Connect opens the same sheet as in Settings.")
    }

    @Test("confirm cards: the customer presses them, never the model")
    func confirm() {
        guard case .confirm(let pkce) = slack(.confirm(.slackPKCE)).card,
              case .confirm(let publish) = slack(.confirm(.companyPublish(company: "Acme"))).card
        else { Issue.record("no confirm card"); return }
        #expect(pkce.question == "Turn on PKCE for the Slack app?")
        #expect(pkce.detail == "This can't be undone.")
        #expect(pkce.footnote == "Only you can press this — Claude can't.")
        #expect([pkce.confirm, pkce.cancel] == ["Confirm", "Cancel"])
        #expect(publish.question == "Publish the setup for Acme?")
        #expect(publish.detail == "Everyone at Acme will see the Slack app's new About text.")

        let changes = ["Add scopes: reactions:read", "Turn on PKCE sign-in"]
        guard case .confirm(let update) = slack(.confirm(.slackUpdate(changes: changes, pkce: true))).card,
              case .confirm(let same) = slack(.confirm(.slackUpdate(changes: [], pkce: false))).card
        else { Issue.record("no update card"); return }
        #expect(update.question == "Update the company's Slack app?")
        #expect(update.detail == "Add scopes: reactions:read. Turn on PKCE sign-in. PKCE can't be turned off again.")
        #expect(same.question == "No changes; adopt this app?")
        #expect(same.detail == "Its settings already match Watchtower's.")
    }

    @Test("a secret card names where the value goes; a fixed place shows no line")
    func secretDestination() {
        guard case .secret(let mail) = slack(.secret(label: "Password",
                                                     destination: "imap.example.com:993 (ssl) as alice@example.com")).card,
              case .secret(let fixed) = slack(.secret(label: "Token")).card
        else { Issue.record("no secret card"); return }
        #expect(mail.destination == "Sends it to imap.example.com:993 (ssl) as alice@example.com")
        #expect(fixed.destination == nil)
        #expect(Pres.mailDestination(host: "imap.example.com", port: 993, security: "ssl", username: "alice@example.com")
            == "imap.example.com:993 (ssl) as alice@example.com")
        #expect(Pres.calendarDestination(url: "https://dav.example.com/", username: "alice")
            == "https://dav.example.com/ as alice")
        #expect(Pres.headerDestination(header: "X-Api-Key", url: "https://mcp.example.com/mcp")
            == "the X-Api-Key header of https://mcp.example.com/mcp")
        #expect(Pres.variableDestination(variable: "API_KEY", commandLine: "npx -y acme-mcp")
            == "the API_KEY variable of npx -y acme-mcp")
    }

    @Test("a confirm card shows exactly what it applies to")
    func confirmSubject() {
        func card(_ confirm: ConnectAssistantConfirm) -> Pres.ConfirmCard? {
            guard case .confirm(let card) = slack(.confirm(confirm)).card else { return nil }
            return card
        }
        let command = card(.quickConnection(name: "docs", server: .command("npx -y acme-mcp --read-only")))
        #expect(command?.question == "Turn on the docs connection?")
        #expect(command?.subject == "Runs: npx -y acme-mcp --read-only")
        #expect(command?.detail == "Watchtower will run this command, and the assistant will be able to use its tools.")
        let url = card(.quickConnection(name: "docs", server: .url("https://mcp.example.com/mcp")))
        #expect(url?.subject == "Connects to: https://mcp.example.com/mcp")
        #expect(url?.detail
            == "Watchtower will connect to this server, and the assistant will be able to use its tools.")
        let google = card(.ownGoogleClient(clientID: "1234-acme.apps.googleusercontent.com"))
        #expect(google?.subject == "Client ID: 1234-acme.apps.googleusercontent.com")
        #expect(google?.question == "Use your own Google project to sign in?")
        let publish = card(.companyPublish(company: "Acme", services: ["Slack", "Google Workspace"]))
        #expect(publish?.subject == "Publishes: Slack, Google Workspace")
        #expect(card(.companyPublish(company: "Acme"))?.subject == nil)
        #expect(card(.slackPKCE)?.subject == nil)
        #expect(card(.companyReplace(company: "Acme"))?.subject == nil)
    }

    @Test("done counts the service's accounts in its own word")
    func done() {
        #expect(slack(.done(accounts: 2, noun: .workspace)).status
            == .init(kind: .success, text: "Slack is connected — 2 workspaces"))
        let jira = Pres(service: "Jira", harness: codex, mode: .browser, state: .done(accounts: 1, noun: .site))
        #expect(jira.status?.text == "Jira is connected — 1 site")
        #expect(jira.actions.isEmpty)
    }
}
