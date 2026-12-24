import ChatUI
import ChatWire
import DesignKit
import SwiftUI
import WatchtowerCore

/// The Mac's agent-action card on the Inbox, the target chat and the automation editor: a thin adapter, with no layout
/// of its own, from a loaded `AgentAction` row and the host's closures to ChatUI's `AgentActionCard` — the one card the
/// chat and the iPhone draw too (ask #1409). It keeps the parameters the Mac card always took, and adds the Mac-only
/// pieces as services: the `save_automation` body, the Inbox target-button row, Reconnect Slack and in-app Open.
struct MacAgentActionCard: View {
    let action: AgentAction
    let inFlight: Bool
    let onApprove: () -> Void
    let onReject: () -> Void
    let onRetry: () -> Void
    /// Why this card's last Approve/Reject/Retry failed (`AgentActionFeed.rowErrors`). On a still-`pending` row whose
    /// APPROVE failed (e.g. SQLITE_BUSY, the row never moved) Approve becomes Retry, re-running the same approve; a
    /// failed Reject keeps its labels — Reject is its retry.
    var gestureError: AgentActionFeed.RowError?
    /// Follows an applied action to what it produced. Nil hides the in-app "Open" button; a web destination (a created
    /// Jira issue) still links, since opening a browser needs no navigation.
    var onOpen: ((AgentActionDestination) -> Void)?
    /// Approve with the owner's card edits (`actions approve --patch`), for a tool whose card is editable. Nil = the
    /// card offers no edits and Approve runs `onApprove`.
    var onApproveEdited: ((String) -> Void)?
    /// Allow always on a chat's built-in call (`builtin_tool_call`): approve and save the rule its card offers. Nil
    /// hides the button.
    var onApproveAlways: (() -> Void)?
    /// Opens the browser panel of the chat a `browser_signin` card came from (#3215). Nil hides **Open the panel**.
    var onOpenBrowserPanel: ((AgentAction) -> Void)?
    /// Names a workbench by id, for a chat's workbench-tool proposal whose args pin `workbench_id`. Nil shows "#<id>".
    var workbenchName: ((Int64) -> String?)?
    /// Re-consents a Slack account whose token lacks the send grant and returns why it failed, nil on success. Nil
    /// hides the button.
    var onReconnectSlack: ((Int64) async -> SlackReconnectOutcome)?
    /// Reconnect Slack's waiting line for an account while a card's sign-in for it runs, read from the accounts view
    /// model (`AppState.cardSlackSignInWait`), so a card drawn again mid-sign-in still shows it; nil when none runs.
    /// Nil draws no line: the button keeps its spinner.
    var reconnectSlackWait: ((Int64) -> SlackSignInWait?)?
    /// Where the proposal came from, above the card — "⚙ <automation> · run #<n>". Nil shows nothing.
    var contextLabel: String?
    /// Opens what `contextLabel` names (the automation's card, run open). Nil renders the label as plain text.
    var onOpenContext: (() -> Void)?
    /// The editor chat's newest draft text (the Draft panel's); a pending `save_automation` card whose text differs
    /// warns. nil elsewhere.
    var latestDraftText: String?
    /// The editor chat's cached dry runs, recipe text → the sessions each starts; the save card shows the ones of its
    /// own text. Unused where `latestDraftText` is nil.
    var draftSessions: [String: AutomationDryRunSessions] = [:]
    /// Dismiss on a session call whose outcome is unknown (`ConnectorCallProposal.awaitsDismissal`). Nil hides it.
    var onDismiss: (() -> Void)?
    /// A session-applied call (an assistant connector call): whether the live chat session that proposed it still waits
    /// on it. False shows "Chat session ended" and offers no Approve.
    var sessionHoldsCall = false
    /// The Inbox target button's state of this `create_target` proposal; nil elsewhere. When it is `.stuck` the card
    /// draws the shared "Didn't finish" line with **Try again** in place of its Approve/Retry row.
    var targetButtonState: ArtifactTargetButtonState?
    /// False on an older proposal of an Inbox target button whose newest row is another one: no Try again.
    var offersRetry = true

    var body: some View {
        ChatUI.AgentActionCard(action: action, services: services, contextLabel: contextLabel,
                               onOpenContext: onOpenContext, offersRetry: offersRetry)
            .environment(\.chatUIStyle, DesignKitChatStyle())
            .environment(\.chatHostText, .mac)
    }

    var services: ChatApprovalServices {
        let save = Self.saveModel(action)
        let approve = onApprove
        let approveEdited = onApproveEdited
        let approveAlways = onApproveAlways
        let reject = onReject
        let retry = onRetry
        let dismiss = onDismiss
        let holds = sessionHoldsCall
        let state = Self.state(inFlight: inFlight, gestureError: gestureError)
        let row = Self.targetRow(targetButtonState, status: action.status)
        let busy = inFlight
        var services = ChatApprovalServices(
            decide: { _, answer in
                switch answer {
                case .approve(nil): approve()
                case .approve(let patch?): approveEdited?(patch)
                case .answer(let browser): if let patch = browser.patch { approveEdited?(patch) }
                case .reject: reject()
                }
            },
            state: { _ in state },
            approveAlways: approveAlways.map { always in { _ in always() } },
            approveEdited: onApproveEdited != nil,
            retry: { _ in retry() },
            dismiss: dismiss.map { dismiss in { _ in dismiss() } },
            reconnectSlack: onReconnectSlack,
            reconnectSlackWaiting: reconnectSlackWait.map { wait in { wait($0)?.view } },
            openDestination: onOpen,
            sessionHoldsCall: { _ in holds },
            title: { _ in save?.title },
            details: { action in
                Self.details(save, action: action, latestDraftText: latestDraftText, draftSessions: draftSessions)
            },
            decisionOverride: { _ in Self.targetRowView(row, inFlight: busy, onTryAgain: retry) },
            workbenchName: workbenchName
        )
        services.answersBrowserCards(openPanel: onOpenBrowserPanel, sendsAnswer: approveEdited != nil)
        return services
    }

    // MARK: - The Mac's pieces

    /// Reconnect Slack's waiting line while the browser sign-in runs: its texts and what its Cancel does.
    struct SlackSignInWait {
        let copy: SignInWaitCopy
        let cancel: () -> Void

        var view: AnyView {
            AnyView(SignInWaitLine(line: copy.line, hint: copy.hint, cancelTitle: copy.cancelTitle, onCancel: cancel))
        }
    }

    /// The row's decision state as the shared card reads it: the CLI call in flight and why the last one failed.
    static func state(inFlight: Bool, gestureError: AgentActionFeed.RowError?) -> ChatApprovalState {
        ChatApprovalState(
            showsButtons: true, canAnswer: true, line: nil, inFlight: inFlight, gestureError: gestureError?.message,
            approveFailed: gestureError?.isApprove == true,
            approveFailedAlways: gestureError?.isApproveAlways == true,
            // An applied create_track's failed `tracks start` stays on its card.
            gestureErrorOutlivesRow: gestureError?.verb == AgentActionFeed.startVerb
        )
    }

    /// One args decode per render for a `save_automation` card; nil for every other tool.
    static func saveModel(_ action: AgentAction) -> SaveAutomationCardModel? {
        action.tool == SaveAutomationCardModel.tool ? SaveAutomationCardModel(action: action) : nil
    }

    static func details(
        _ save: SaveAutomationCardModel?,
        action: AgentAction,
        latestDraftText: String?,
        draftSessions: [String: AutomationDryRunSessions]
    ) -> AnyView? {
        guard let save else { return nil }
        return AnyView(SaveAutomationCardDetails(
            model: save, actionID: action.id,
            differsFromDraft: action.isPending && save.differsFromDraft(latestDraftText),
            sessions: save.draftSessions(latestDraftText: latestDraftText, isPending: action.isPending,
                                         dryRunSessions: draftSessions)
        ))
    }

    /// What an Inbox target button's proposal draws in place of the decision row: an approved or executing row the
    /// button calls stuck, or whose Try again failed without moving it, offers Try again on the same row; one in
    /// flight shows progress only (no Retry while our own or a recent apply may still land). Every other row keeps
    /// its row.
    enum TargetRow: Equatable {
        case stuck, inFlight, decision
    }

    static func targetRow(_ state: ArtifactTargetButtonState?, status: String) -> TargetRow {
        switch state {
        case .stuck?:
            return .stuck
        case .failed?:
            return status == "failed" ? .decision : .stuck
        case .creating?:
            return .inFlight
        default:
            return .decision
        }
    }

    private static func targetRowView(_ row: TargetRow, inFlight: Bool, onTryAgain: @escaping () -> Void) -> AnyView? {
        switch row {
        case .stuck:
            AnyView(ArtifactTargetStuckLine(onTryAgain: onTryAgain)
                .controlSize(.small)
                .disabled(inFlight)
                .accessibilityIdentifier("agentAction.targetStuck"))
        case .inFlight:
            AnyView(ProgressView()
                .controlSize(.small)
                .accessibilityIdentifier("agentAction.targetCreating"))
        case .decision:
            nil
        }
    }
}

// MARK: - The shared rules, under the names the Mac's surfaces use

extension MacAgentActionCard {
    static let confluenceEditTool = ConfluenceEdit.tool

    static func title(for action: AgentAction) -> String { ReactionToolCatalog.title(for: action.tool) }
    static func summaryLines(for action: AgentAction) -> [String] { ActionSummaryLines.summaryLines(for: action) }
    static func confluenceEdit(for action: AgentAction) -> ConfluenceEdit? { ConfluenceEdit.proposal(for: action) }
    static func canApprove(_ action: AgentAction) -> Bool { ConfluenceEdit.canApprove(action) }

    static func diffText(before: String, after: String) -> AttributedString {
        ChatUI.AgentActionCard.diffText(before: before, after: after)
    }

    /// The Inbox row's buttons for `action`: the card's own presses. A row approves plainly, so where the card's
    /// Approve needs more — the Slack workspace pick, the automation editor of a `save_automation`, a session call no
    /// session holds, a Watchman proposal's whole text (the row cuts it to two lines) — Approve stays on the native card behind **Edit…** / **Open Draft**. `offersRetry` false (a
    /// target button's row with a newer row of the same button): no Retry, as the native card's `offersRetry`. A failed
    /// row that waits on a Retry also offers Reject, which closes it (board #1237).
    static func rowButtons(
        for action: AgentAction, sessionHolds: Bool, offersRetry: Bool = true
    ) -> [InboxRowActionsContent.ActionButton] {
        if action.isExecuting { return [] }
        guard action.isPending else {
            let offer: [InboxRowActionsContent.ActionButton] = switch ChatUI.AgentActionCard.settledOffer(for: action) {
            case .retry: offersRetry ? [.retry] : []
            case .dismiss: [.dismiss]
            case .none: []
            }
            // A failure the owner will not retry closes with Reject (board #1237).
            return offer + (action.canRejectFailure ? [.reject] : [])
        }
        if action.tool == SaveAutomationCardModel.tool { return [.openDraft, .reject] }
        let approves = switch ChatUI.AgentActionCard.pendingApproval(for: action, editsSlack: true) {
        case .session:
            ConnectorCallProposal.canApprove(action, sessionHolds: sessionHolds)
                && ConnectorCallProposal(action: action) != nil
        case let .slack(slack): slack.canApprove(text: slack.text, pick: nil)
        case .plain: !ChatAgentAction.wholeTextTools.contains(action.tool)
        case .browser, .none: false
        }
        // A chat's built-in call takes no edits (Go refuses a patch): its row opens the card read-only instead.
        // A browser card is answered on the card itself.
        let open: InboxRowActionsContent.ActionButton = if action.isBrowserCard {
            .openCard
        } else {
            action.tool == ChatAgentAction.builtinToolCallTool ? .viewCall : .edit
        }
        return (approves ? [.approve] : []) + [.reject, open]
    }

    /// The proposal's own words, what an Inbox row shows under its line: the card's summary of the args. The tool's
    /// name, which the row or its card already shows, only when there is nothing else to say.
    static func rowSummary(for action: AgentAction, workbenchName: ((Int64) -> String?)? = nil) -> String {
        if action.tool == SaveAutomationCardModel.tool { return SaveAutomationCardModel(action: action).title }
        if let builtin = BuiltinCallProposal.rowLine(for: action) { return builtin }
        let detail: [String] = if let connector = ConnectorCallProposal(action: action) {
            [connector.server, connector.toolName]
        } else if ConnectorCallProposal.isConnectorCall(action) {
            [] // unreadable: the card falls back to raw args, the row to the name
        } else if let slack = SlackSendProposal(action: action) {
            [slack.recipientLine, slack.text]
        } else {
            ActionSummaryLines.displayLines(for: action, workbenchName: workbenchName)
        }
        let words = detail.filter { !$0.isEmpty }
        return words.isEmpty ? title(for: action) : words.joined(separator: " · ")
    }
}

// MARK: - The chat's services

extension ChatApprovalServices {
    /// The Mac chat's approval cards on the conversation's `AgentActionFeed`: a part resolves to its loaded row, and
    /// every decision goes through `watchtower actions …` with the owner-confirm (D12), never `chat.sock` — so the
    /// cards stay live while the chat's socket is unreachable.
    @MainActor
    static func mac(
        feed: AgentActionFeed,
        highlighted: ((AgentAction) -> Bool)? = nil,
        reconnectSlack: @escaping (Int64) async -> SlackReconnectOutcome,
        reconnectSlackWait: @escaping (Int64) -> MacAgentActionCard.SlackSignInWait?,
        sessionHolds: @escaping (AgentAction) -> Bool,
        openBrowserPanel: ((AgentAction) -> Void)? = nil
    ) -> ChatApprovalServices {
        // The digest of what the card showed (AGENT-07): the stored args of a loaded row, the payload's digest before
        // it loads. A card without one offers no Approve.
        let approve: (AgentAction, String?) -> Void = { action, patch in
            guard let digest = action.approveDigest else { return }
            Task { await feed.approve(action.id, digest: digest, patch: patch) }
        }
        var services = ChatApprovalServices(
            // The row is what the owner acts on; only the feed knows that the engine calls an edit interrupted.
            resolve: { payload in feed.rows.first { $0.id == payload.id }?.withServerFlags(of: payload) },
            decide: { action, answer in
                switch answer {
                case .approve(let patch): approve(action, patch)
                case .answer(let browser): if let patch = browser.patch { approve(action, patch) }
                case .reject:
                    Task { await feed.reject(action.id) }
                }
            },
            state: { action in
                MacAgentActionCard.state(inFlight: feed.inFlight.contains(action.id), gestureError: feed.rowErrors[action.id])
            },
            approveAlways: { action in
                // Pinned like Approve (AGENT-07): no digest, no Allow always.
                guard let digest = action.approveDigest else { return }
                Task { await feed.approveAlways(action.id, digest: digest) }
            },
            approveEdited: true,
            retry: { action in Task { await feed.retry(action.id) } },
            dismiss: { action in Task { await feed.dismiss(action.id) } },
            approveAll: { turn in Task { await feed.approveAllPending(forTurn: turn) } },
            reconnectSlack: reconnectSlack,
            reconnectSlackWaiting: { reconnectSlackWait($0)?.view },
            sessionHoldsCall: sessionHolds,
            title: { MacAgentActionCard.saveModel($0)?.title },
            details: { action in
                MacAgentActionCard.details(MacAgentActionCard.saveModel(action), action: action, latestDraftText: nil,
                                           draftSessions: [:])
            },
            highlighted: highlighted
        )
        services.answersBrowserCards(openPanel: openBrowserPanel, sendsAnswer: true)
        return services
    }

    /// The agent browser's cards on the Mac: the browser panel is on this machine, and an answer goes out as a patch.
    fileprivate mutating func answersBrowserCards(openPanel: ((AgentAction) -> Void)?, sendsAnswer: Bool) {
        answersBrowserGrant = sendsAnswer
        finishesBrowserSignin = sendsAnswer
        openBrowserPanel = openPanel
    }
}
