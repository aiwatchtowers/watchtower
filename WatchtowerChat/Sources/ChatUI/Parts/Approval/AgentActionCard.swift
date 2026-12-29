import ChatWire
import SwiftUI
import WatchtowerDesign

/// One agent action — a write-tool proposal — as a card, the same on the Mac and the iPhone (ask #1409): the Mac's
/// chat, Inbox, target chat and automation editor, and the phone's chat. Generic over the tool: the argument rendering
/// is the only per-tool code; state comes from the row (Go owns transitions), so the card never guesses what happened.
/// Every effect goes through the injected `ChatApprovalServices`; a capability that is nil hides its control. The look
/// comes from `ChatUIStyle` (the Mac's accent card, the phone's card).
public struct AgentActionCard: View {
    let action: ChatAgentAction
    let services: ChatApprovalServices
    /// Where the proposal came from, above the card ("⚙ <automation> · run #<n>"); nil shows nothing.
    let contextLabel: String?
    /// Opens what `contextLabel` names; nil renders the label as plain text.
    let onOpenContext: (() -> Void)?
    let outlined: Bool
    /// False on an older proposal of an Inbox target button whose newest row is another one: no Retry.
    let offersRetry: Bool

    /// The engine's title, for a card drawn from its payload whose tool the catalog does not know.
    let fallbackTitle: String?
    /// Where the card is drawn: outside the feed, the feed's own card, or a feed action row's details.
    let presentation: Presentation

    @Environment(\.chatUIStyle) var style
    @Environment(\.chatHostText) var hostText

    /// The owner's unsent edits, stamped with the row they were made on (`draftKey`): once the row settles or its args
    /// change, they are dropped, so nothing approves args the owner did not see.
    @State var storedDrafts: CardDrafts?
    /// The card's own Slack gestures: an edit that could not be encoded, and the outcome of Reconnect Slack.
    @State var slackMessage: String?
    @State private var reconnecting = false

    public init(
        action: ChatAgentAction,
        services: ChatApprovalServices,
        contextLabel: String? = nil,
        onOpenContext: (() -> Void)? = nil,
        outlined: Bool = false,
        offersRetry: Bool = true
    ) {
        self.init(action: action, services: services, contextLabel: contextLabel, onOpenContext: onOpenContext,
                  outlined: outlined, offersRetry: offersRetry, fallbackTitle: nil, drafts: nil)
    }

    /// `fallbackTitle`: the payload's title (ApprovalPartView). `drafts`: edits a test starts the card with.
    init(
        action: ChatAgentAction,
        services: ChatApprovalServices,
        contextLabel: String? = nil,
        onOpenContext: (() -> Void)? = nil,
        outlined: Bool = false,
        offersRetry: Bool = true,
        fallbackTitle: String?,
        drafts: CardDrafts?,
        presentation: Presentation = .standard
    ) {
        self.action = action
        self.services = services
        self.contextLabel = contextLabel
        self.onOpenContext = onOpenContext
        self.outlined = outlined
        self.offersRetry = offersRetry
        self.fallbackTitle = fallbackTitle
        self.presentation = presentation
        _storedDrafts = State(initialValue: drafts)
    }

    /// Where a card is drawn (spec 2026-12-06-chat-compact-action-cards).
    public enum Presentation: Equatable, Sendable {
        /// The Inbox, the target chat, the automation editor: the kind's title over the call, a built-in call's
        /// description among its fields.
        case standard
        /// The chat feed's card: the action's headline (`ActionHeadline`) as its title, the kind's title the small label
        /// before it.
        case feed
        /// The details of a feed's action row (`ActionRow`): the body with no frame, no header and no pending buttons; a
        /// settled built-in call shows its whole call rather than the one line it closed to.
        case details
    }

    /// The header's title and its small label for this presentation: outside the feed the card's title alone; in the
    /// feed the headline, with the card's title as the label when it says something else.
    static func headerTitles(
        presentation: Presentation, cardTitle: String, headline: String
    ) -> (title: String, label: String?) {
        guard presentation != .standard else { return (cardTitle, nil) }
        return (headline, headline == cardTitle ? nil : cardTitle)
    }

    /// The italic reason line under the body: outside the feed and in a row's details always (the row's one-line
    /// headline may cut it); on the feed's card only when the headline could not carry the whole reason (it has more
    /// than one line). Which helper asked is never in the headline, so there its line stands alone. A browser card quotes
    /// the agent's reason itself (`browserLines`), so it has that line alone too (`browserAskedByLine`).
    static func reasonLine(_ action: ChatAgentAction, presentation: Presentation) -> String? {
        if action.isBrowserCard { return browserAskedByLine(action) }
        if presentation == .feed, ActionHeadline.reasonIsHeadline(action) { return AskerReason(action.reason).askedByLine }
        return action.reason.isEmpty ? nil : action.reason
    }

    /// Which helper asked for the browser. Go adds the line to the row's reason and leaves the args the agent's own
    /// words, on one line (`agentbrowser.CardChat`), so a line already in the args is the agent's text and names nobody.
    /// The row is compared as Go writes it, untrimmed: `AskerReason.reason` is trimmed by Foundation, which also takes
    /// characters Go keeps (U+200B).
    private static func browserAskedByLine(_ action: ChatAgentAction) -> String? {
        guard let line = AskerReason(action.reason).askedByLine, let reason = BrowserCardProposal(action: action)?.reason,
              !reason.isEmpty, action.reason == reason + "\n" + line else { return nil }
        return line
    }

    /// The owner's unsent edits on one row: the Slack text and workspace pick, the connector input, a browser
    /// card's sites.
    struct CardDrafts: Equatable {
        let key: String
        var slack: String?
        var pick: Int?
        var connector: String?
        var sites: String?
    }

    /// The row an edit was made on: its id, status and args. Edits made under another key are not this row's.
    static func draftKey(_ action: ChatAgentAction) -> String {
        "\(action.id)|\(action.status)|\(action.argsSHA256)|\(action.argsJSON.utf8.count)"
    }

    /// The edits that belong to the row as it is now; empty when they were made on another state of it.
    var drafts: CardDrafts {
        let key = Self.draftKey(action)
        if let storedDrafts, storedDrafts.key == key { return storedDrafts }
        return CardDrafts(key: key)
    }

    func editDrafts(_ change: (inout CardDrafts) -> Void) {
        var next = drafts
        change(&next)
        storedDrafts = next
    }

    var slackPickBinding: Binding<Int?> {
        Binding(get: { drafts.pick }, set: { pick in editDrafts { $0.pick = pick } })
    }

    /// The card's title: the screen's own (save_automation), else the catalog's; a payload-drawn card of a tool the
    /// catalog does not know keeps the engine's title rather than the raw tool id.
    static func cardTitle(for action: ChatAgentAction, fallback: String?) -> String {
        if !action.argsStored, ActionToolCatalog.info(for: action) == nil, let fallback, !fallback.isEmpty {
            return fallback
        }
        return title(for: action)
    }

    /// After a sign-in that reported no error — which a cancelled one does not either, and a grant Slack still refused
    /// send for neither.
    static let reconnectDoneNote = "Sign-in closed. Press Retry — if sending is still refused, Slack has not "
        + "allowed it for this workspace yet (its app settings or admin must)."
    /// The sign-in moved to Connections → Slack (the connect flow in the browser, or its connect section).
    static let reconnectHandedOffNote = "Finish connecting in your browser or in Connections → Slack, "
        + "then press Retry."

    /// The card's line after a Reconnect Slack; nil after a Cancel, which clears any earlier note: idle, no error.
    static func reconnectNote(_ outcome: SlackReconnectOutcome) -> String? {
        switch outcome {
        case .signedIn: reconnectDoneNote
        case .handedOff: reconnectHandedOffNote
        case .cancelled: nil
        case let .failed(reason): "Reconnect failed: \(reason)"
        }
    }

    /// The screen's waiting line while a card's Reconnect Slack sign-in for `accountID` runs — the screen's state, not
    /// this card's, so a card drawn again mid-sign-in shows it; nil when none runs or the screen draws none (the
    /// button, and its spinner while this card's own press runs, show then).
    static func reconnectWaitLine(accountID: Int64, services: ChatApprovalServices) -> AnyView? {
        services.reconnectSlackWaiting.flatMap { $0(accountID) }
    }

    /// Whether the screen's Reconnect Slack sign-in for this card's account waits in the browser: the card then shows
    /// the waiting line and hides its decision row (Retry) and the retry note until the wait ends.
    /// The retry note under a failed external card; hidden with Retry while the card's sign-in waits.
    static func showsRetryNote(_ action: ChatAgentAction, signInWaits: Bool) -> Bool {
        action.status == "failed" && action.external && !action.isSessionApplied && !signInWaits
    }

    static func signInWaits(_ action: ChatAgentAction, services: ChatApprovalServices) -> Bool {
        guard let accountID = reconnectAccount(action, services: services) else { return false }
        return reconnectWaitLine(accountID: accountID, services: services) != nil
    }

    /// The shared human name (`ActionToolCatalog`) — the same words the Inbox cheat sheet and Settings use.
    static func title(for action: ChatAgentAction) -> String {
        action.isBrowserCard ? BrowserCardProposal.headline(for: action) : ActionToolCatalog.title(for: action)
    }

    /// The per-tool lines (`ChatWire.ActionSummaryLines`).
    static func summaryLines(for action: ChatAgentAction) -> [String] {
        ActionSummaryLines.summaryLines(for: action)
    }

    /// How far one body line runs. A payload's raw args can run to 4000 characters: bounded, as the phone's card always
    /// was, but for a tool approved as its card shows it (`approvedAsShownTools`).
    static func bodyLineLimit(for action: ChatAgentAction) -> Int? {
        action.argsStored || ChatAgentAction.approvedAsShownTools.contains(action.tool) ? nil : payloadLineLimit
    }

    static let payloadLineLimit = 12

    /// The summary lines the card draws. A payload's empty lines are left out: a daemon one version behind sends no
    /// `args_display` and does not say whether it was clipped, which reads as one empty line. A row draws its lines as
    /// they are.
    static func bodyLines(for action: ChatAgentAction, workbenchName: ((Int64) -> String?)? = nil) -> [String] {
        let lines = ActionSummaryLines.displayLines(for: action, workbenchName: workbenchName)
        return action.argsStored ? lines : lines.filter { !$0.isEmpty }
    }

    var sessionHolds: Bool { services.sessionHoldsCall?(action) ?? false }
    var state: ChatApprovalState? { services.state?(action) }
    var inFlight: Bool { state?.inFlight ?? false }
    var editsSlack: Bool { Self.editsSlack(action, services: services) }

    static func statusLabel(for action: ChatAgentAction, sessionHolds: Bool) -> String {
        if action.isInterrupted { return "Interrupted" }
        if ConnectorCallProposal.isConnectorCall(action) {
            return ConnectorCallProposal.statusLabel(for: action, sessionHolds: sessionHolds)
        }
        if action.isBrowserCard { return BrowserCardProposal.statusLabel(for: action) }
        if let line = action.lineState { return line }
        switch action.status {
        case "pending": return "Awaiting your approval"
        case "approved": return "Approved"
        case "executing": return "Executing…"
        case "applied": return "Done"
        case "rejected": return "Rejected"
        case "failed": return "Failed"
        default: return action.status
        }
    }

    /// A browser card that closed unanswered (the time ran out, the agent stopped asking) is no failure of anything.
    static func headerKind(for action: ChatAgentAction) -> ChatApprovalHeader.Kind {
        if let line = action.lineKind {
            return switch line {
            // Not `.waiting`: that is the owner's turn, and this line waits for the agent.
            case .waiting: .neutral
            case .done: .done
            case .failed: .failed
            }
        }
        return action.isBrowserCard && action.status == "failed" ? .neutral : headerKind(action.status)
    }

    /// The icon of a line to an agent, by what became of it; nil for every other card.
    static func lineIcon(for action: ChatAgentAction) -> String? {
        switch action.lineKind {
        case .waiting: "arrow.right"
        case .done: ActionRow.icon(.done)
        case .failed: ActionRow.icon(.failed)
        case nil: nil
        }
    }

    static func headerKind(_ status: String) -> ChatApprovalHeader.Kind {
        switch status {
        case "pending": .waiting
        case "applied": .done
        case "failed": .failed
        default: .neutral
        }
    }

    /// An edit of an artifact whose end is not known (`ChatAgentAction.isInterrupted`): nothing here can settle it, so
    /// the card offers no action.
    public static let interruptedLine = "Interrupted. Check the artifact's current version."

    public var body: some View {
        // One args decode per render for a connector card and for a built-in call's card.
        let connector = ConnectorCallProposal(action: action)
        let builtin = BuiltinCallProposal(action: action)
        let isBuiltin = action.tool == BuiltinCallProposal.tool
        // One result decode per render for a built-in card: its state, closed line and rule line all read it.
        let rule = isBuiltin ? BuiltinCallProposal.ruleOutcome(of: action) : nil
        let builtinState = isBuiltin ? BuiltinCallProposal.state(of: action, proposal: builtin, outcome: rule) : .pending
        let details = services.details?(action)
        let signInWaits = Self.signInWaits(action, services: services)
        let cardBody = VStack(alignment: .leading, spacing: Spacing.regular) {
            if let contextLabel {
                contextLine(contextLabel)
            }
            if presentation == .details {
                EmptyView()
            } else if isBuiltin {
                builtinHeader(builtin, state: builtinState)
            } else {
                let cardTitle = services.title?(action) ?? Self.cardTitle(for: action, fallback: fallbackTitle)
                let titles = Self.headerTitles(
                    presentation: presentation, cardTitle: cardTitle,
                    headline: ActionHeadline.headline(for: action, proposal: nil, title: cardTitle)
                )
                style.approvalHeader(ChatApprovalHeader(
                    title: titles.title,
                    status: Self.statusLabel(for: action, sessionHolds: sessionHolds),
                    external: action.external, kind: Self.headerKind(for: action), icon: Self.lineIcon(for: action),
                    label: titles.label
                ))
                .chatPressTarget(titles.title, id: "approval:\(action.id)")
            }
            if isBuiltin {
                BuiltinCallDetails(action: action, proposal: builtin, cutNote: hostText.builtinCallCut, outcome: rule,
                                   presentation: presentation)
            } else {
                content(details: details, connector: connector)
            }
            if let edit = Self.confluenceEdit(for: action) {
                ConfluenceEditChangesView(edit: edit)
            }
            if action.isPending, editsSlack, let slack = SlackSendProposal(action: action) {
                SlackSendEditor(proposal: slack, text: slackTextBinding(slack), draftKey: Self.draftKey(action),
                                pick: slackPickBinding)
                    .disabled(inFlight)
            }
            // A built-in card words its reason itself (`builtinLines`).
            if !isBuiltin, let reason = Self.reasonLine(action, presentation: presentation) {
                Text(verbatim: reason).font(.caption).foregroundStyle(.secondary).italic()
            }
            if action.isInterrupted {
                Text(Self.interruptedLine)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier("agentAction.interrupted")
            }
            outcome
            links
            // A session-applied call's status line words its known errors; a built-in card's closed line its own.
            if !action.error.isEmpty, !ConnectorCallProposal.labelCarriesError(action),
               !isBuiltin || Self.builtinShowsError(action, proposal: builtin, state: builtinState) {
                Text(action.error).font(.caption).foregroundStyle(action.isBrowserCard ? Color.secondary : .red)
            }
            if let shown = Self.shownGestureError(state, action: action) {
                Label(shown, systemImage: "exclamationmark.triangle.fill")
                    .font(.caption)
                    .foregroundStyle(.red)
                    .textSelection(.enabled)
                    .accessibilityIdentifier("agentAction.gestureError")
            }
            // Only a FAILED row can have left a half-finished external write: Apply claims the row before it runs the
            // tool, so an `approved` one provably never reached Jira. (A Confluence edit is version-checked, so its
            // note says why a retry cannot double-write.)
            if Self.showsRetryNote(action, signInWaits: signInWaits) {
                style.approvalRetryNote(
                    action.tool == SlackSendProposal.tool ? Self.slackRetryNote : ConfluenceEdit.retryNote(for: action)
                )
            }
            if let accountID = Self.reconnectAccount(action, services: services), let reconnect = services.reconnectSlack {
                reconnectRow(accountID, reconnect)
            }
            if let slackMessage {
                Text(slackMessage)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier("agentAction.slackMessage")
            }
            // While the card's Reconnect Slack waits in the browser, its waiting line is the one action: no Retry
            // under it until the wait ends (the chat-card-waiting mockup).
            if !signInWaits {
                decision(connector: connector, builtin: builtin)
            }
        }
        // The owner copies ids and commands out of a card, in a feed where a long press opens the message's menu too.
        .environment(\.chatTextSelectable, true)
        if presentation == .details {
            cardBody
        } else {
            style.approvalCard(AnyView(cardBody), outlined: outlined)
        }
    }

    @ViewBuilder
    private func content(details: AnyView?, connector: ConnectorCallProposal?) -> some View {
        if let details {
            details
        } else if action.isBrowserCard {
            browserContent(BrowserCardProposal(action: action))
        } else if let connector {
            ConnectorCallDetails(proposal: connector, draft: connectorDraftBinding, draftKey: Self.draftKey(action),
                                 approval: connectorApproval(connector))
                .disabled(inFlight)
        } else if let choose = Self.slackChooseLine(action, editsSlack: editsSlack, hostText: hostText) {
            // Nothing to pick with here: say where to choose, and offer no Approve (`pendingApproval`).
            Text(choose).font(.callout).fixedSize(horizontal: false, vertical: true)
            style.approvalSlackText(SlackSendProposal(action: action)?.text ?? action.argString("text") ?? "")
        } else if let slack = SlackSendProposal(action: action) {
            SlackRecipientLine(proposal: slack)
            // The text is in the editor while the row can still be edited.
            if !(action.isPending && editsSlack) {
                style.approvalSlackText(slack.text)
            }
        } else {
            ForEach(Self.bodyLines(for: action, workbenchName: services.workbenchName), id: \.self) { line in
                Text(line)
                    .font(.callout)
                    .lineLimit(Self.bodyLineLimit(for: action))
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    @ViewBuilder
    private func reconnectRow(_ accountID: Int64, _ reconnect: @escaping (Int64) async -> SlackReconnectOutcome) -> some View {
        if let waiting = Self.reconnectWaitLine(accountID: accountID, services: services) {
            waiting
        } else {
            reconnectButton(accountID, reconnect)
        }
    }

    private func reconnectButton(_ accountID: Int64, _ reconnect: @escaping (Int64) async -> SlackReconnectOutcome) -> some View {
        HStack(spacing: Spacing.regular) {
            Button("Reconnect Slack") {
                Task {
                    reconnecting = true
                    let outcome = await reconnect(accountID)
                    reconnecting = false
                    slackMessage = Self.reconnectNote(outcome)
                }
            }
            .disabled(reconnecting)
            .help("Sign in to Slack again to grant Watchtower permission to send, then Retry")
            .accessibilityIdentifier("agentAction.reconnectSlack")
            if reconnecting { ProgressView().controlSize(.small) }
        }
    }

    @ViewBuilder
    private func contextLine(_ label: String) -> some View {
        if let onOpenContext {
            Button(label, action: onOpenContext)
                .approvalLinkStyle()
                .font(.caption)
                .help("Open the automation run")
                .accessibilityIdentifier("agentAction.contextLabel")
        } else {
            Text(label)
                .font(.caption)
                .foregroundStyle(.secondary)
                .accessibilityIdentifier("agentAction.contextLabel")
        }
    }

    @ViewBuilder
    private var outcome: some View {
        if action.status == "applied", action.tool == ConfluenceEdit.tool {
            // The page is already linked above the diff; name the version the write produced instead of repeating
            // the link.
            Text("Saved as version \(action.resultString("version") ?? "?")").font(.callout)
        } else if action.status == "applied", let link = action.resultWebURL("url") {
            // Any tool that returns a url (+ optional label) links it — label, then key, then the url itself.
            // `resultWebURL` is http/https only, so a `javascript:`/`file:`/custom-scheme result never links.
            Link(action.resultString("label") ?? action.resultString("key") ?? link.absoluteString, destination: link)
                .font(.callout)
        } else if action.status == "applied", let id = action.resultString("target_id") {
            Text("Task #\(id) created").font(.callout)
        } else if action.status == "applied", let board = action.resultString("board_name") {
            Text("Board \(board) connected").font(.callout)
        }
        // A tool that applied but only partly says so in result.warning; the card is the owner's primary surface.
        if action.status == "applied", let warning = action.resultString("warning"), !warning.isEmpty {
            Text(warning).font(.caption).foregroundStyle(.orange)
        }
    }

    /// "Open" for what an applied action produced, and the Slack message a reaction command was placed on. A `.url`
    /// destination is not drawn here — `outcome`'s link already covers it — so this is the in-app path only.
    @ViewBuilder
    private var links: some View {
        let destination = action.destination
        let inApp: AgentActionDestination? = { if case .url = destination { return nil }; return destination }()
        let source = action.sourceMessageURL
        if inApp != nil || source != nil {
            HStack(spacing: Spacing.medium) {
                if let inApp, let open = services.openDestination {
                    Button(openLabel) { open(inApp) }
                        .approvalLinkStyle()
                }
                if let source {
                    Link("Slack message ↗", destination: source)
                }
            }
            .font(.callout)
        }
    }

    private var openLabel: String {
        if let key = action.resultString("key"), !key.isEmpty { return "Open \(key) →" }
        return "Open →"
    }
}
