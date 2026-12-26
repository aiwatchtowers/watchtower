import ChatWire
import SwiftUI

/// The owner's answer to an approval card, as the card hands it to the screen.
public enum ChatApprovalAnswer: Equatable, Sendable {
    /// Approve; `patch` carries the owner's card edits (`actions approve --patch`), nil for a plain approve.
    case approve(patch: String?)
    /// Approve a browser card with its answer (`BrowserCardProposal`): `--patch` on the Mac, `answer` from the phone.
    case answer(BrowserCardAnswer)
    case reject
}

/// How a Reconnect Slack ended, as the screen reports it to the card.
public enum SlackReconnectOutcome: Equatable, Sendable {
    /// The sign-in ran to its end without an error.
    case signedIn
    /// The sign-in continues elsewhere (the Mac's connect flow in the browser,
    /// or its connect section): nothing is granted yet.
    case handedOff
    /// The owner cancelled the sign-in while it waited for the browser: nothing changed, and the card offers
    /// Reconnect Slack again with no note.
    case cancelled
    case failed(String)
}

/// The phone's relay verb for an answer (`chat_action_answer` carries no patch).
public enum ChatApprovalDecision: Sendable, Equatable {
    case approve
    /// Approve a `browser_grant` card with the option and sites the owner picked (#3215).
    case answer(BrowserCardAnswer)
    /// Approve with the card's Allow always rule (a chat's built-in call, #2595): `approve` with `always`.
    case approveAlways
    case reject
    /// Re-run a failed action (mobile Inbox spec §12.9).
    case retry
    /// Dismiss a session call whose outcome is unknown (§12.9).
    case dismiss
}

/// How an approval card's decision row stands, as the screen knows it: whether Approve and Reject show at all (the
/// device may answer), whether they are live (no answer on its way, the chat reachable), the line under them (where to
/// approve instead, the answer on its way, a refusal), and the Mac's gesture state (a CLI call in flight, why the last
/// one failed). Nil from `ChatApprovalServices.state` keeps the default: buttons live on a pending action.
public struct ChatApprovalState: Equatable, Sendable {
    public let showsButtons: Bool
    public let canAnswer: Bool
    public let line: String?
    /// A decision on this card is running (the Mac's CLI call): a spinner, and the row is off.
    public let inFlight: Bool
    /// Why the card's last Approve, Reject or Retry failed; the card hides it once the row says the same or settles.
    public let gestureError: String?
    /// The failed gesture was an approve: the prominent button becomes Retry, re-running the same approve.
    public let approveFailed: Bool
    /// The failed approve was a built-in call's Allow always (#2595): its Retry presses Allow always again, and Allow
    /// stays a plain Allow.
    public let approveFailedAlways: Bool
    /// The failure outlives the row's own state (an applied `create_track` whose `tracks start` failed).
    public let gestureErrorOutlivesRow: Bool
    /// Approve is not offered on this device: the note stands in its place ("Approve on the Mac", "Open Draft — on
    /// your Mac"); Reject keeps `canAnswer` (mobile Inbox spec §12.4). Nil on the Mac and in the phone chat.
    public let approveNote: String?
    /// Retry or Dismiss is not offered on this device (no grant, an older hub): the note stands in its place ("Retry
    /// on the Mac"). Nil keeps the offer.
    public let settledNote: String?
    /// Not delivered (the phone's outbox gave up): the line in red and the press's named Retry ("Retry Approve") as
    /// the row's one button, which re-sends the same action (`ChatApprovalServices.resend`).
    public let undelivered: Undelivered?

    /// A Not delivered press: its line and its named Retry.
    public struct Undelivered: Equatable, Sendable {
        public let line: String
        public let retryTitle: String

        public init(line: String, retryTitle: String) {
            self.line = line
            self.retryTitle = retryTitle
        }
    }

    public init(
        showsButtons: Bool,
        canAnswer: Bool,
        line: String?,
        inFlight: Bool = false,
        gestureError: String? = nil,
        approveFailed: Bool = false,
        approveFailedAlways: Bool = false,
        gestureErrorOutlivesRow: Bool = false,
        approveNote: String? = nil,
        settledNote: String? = nil,
        undelivered: Undelivered? = nil
    ) {
        self.showsButtons = showsButtons
        self.canAnswer = canAnswer
        self.line = line
        self.inFlight = inFlight
        self.gestureError = gestureError
        self.approveFailed = approveFailed
        self.approveFailedAlways = approveFailedAlways
        self.gestureErrorOutlivesRow = gestureErrorOutlivesRow
        self.approveNote = approveNote
        self.settledNote = settledNote
        self.undelivered = undelivered
    }
}

/// What an approval card may do, injected by the screen (ask #1409: one card, both devices). The card calls only these;
/// a capability that is nil hides its control. The Mac answers through `watchtower actions …` (`AgentActionFeed`, with
/// the owner-confirm), the phone through the hub's `chat_action_answer`; neither goes through `chat.sock` (D12).
public struct ChatApprovalServices {
    /// The Mac's loaded row for a part's action; nil (or a nil result) draws the card from the payload.
    public var resolve: ((ChatApprovalPayload) -> ChatAgentAction?)?
    /// Approve or reject, with the exact action the card showed (its args and digest, AGENT-07).
    public var decide: (ChatAgentAction, ChatApprovalAnswer) -> Void
    /// The decision row's state: an answer in flight, a gesture error, the phone's grant and line.
    public var state: ((ChatAgentAction) -> ChatApprovalState?)?
    /// Names a workbench by id (the Mac's list), for a proposal whose raw args pin `workbench_id`; nil shows "#<id>".
    public var workbenchName: ((Int64) -> String?)?
    /// Allow always on a chat's built-in call (`builtin_tool_call`, #2595): approve pinned to the digest shown and save
    /// the rule its card offers (`actions approve --always` on the Mac, `always` on the phone's answer). Nil hides
    /// **Allow always**; Allow and Deny go through `decide`.
    public var approveAlways: ((ChatAgentAction) -> Void)?
    /// The card may edit before approving (the Slack editor and workspace pick, a connector's Edit Input). Off on the
    /// phone: the relay answer carries no patch.
    public var approveEdited = false
    public var retry: ((ChatAgentAction) -> Void)?
    /// Reject on a failed row that waits on a Retry (board #1237, `ChatAgentAction.canRejectFailure`): through `decide`
    /// like a pending Reject. Off where the answering side would not take it (the phone, before its hub says
    /// `chat_actions`).
    public var rejectsFailures = true
    /// Dismiss a session call whose outcome is unknown (`ConnectorCallProposal.awaitsDismissal`).
    public var dismiss: ((ChatAgentAction) -> Void)?
    /// Sends a Not delivered press again (`ChatApprovalState.undelivered`, the phone Inbox's outbox).
    public var resend: ((ChatAgentAction) -> Void)?
    /// Approve every bulk-approvable card of a turn (**Approve all** under a reply).
    public var approveAll: ((_ turnID: String) -> Void)?
    /// Re-consents a Slack account whose token lacks the send grant; says how it ended.
    public var reconnectSlack: ((Int64) async -> SlackReconnectOutcome)?
    /// What the card draws in place of Reconnect Slack for an account: the Mac's waiting line while a card's sign-in for
    /// it runs (the screen's state, so a card drawn again mid-sign-in shows it too), whose Cancel ends that sign-in
    /// (`reconnectSlack` then returns `.cancelled`); nil when none runs. A nil provider keeps a spinner by the button.
    public var reconnectSlackWaiting: ((Int64) -> AnyView?)?
    /// Follows an applied action to what it produced, in the app (`AgentActionDestination`); nil hides **Open →**.
    public var openDestination: ((AgentActionDestination) -> Void)?
    /// A session-applied call: whether the live chat session that proposed it still waits on it. Nil: it does not.
    public var sessionHoldsCall: ((ChatAgentAction) -> Bool)?
    /// The card's own title for a tool the app draws itself (the Mac's `save_automation`); nil keeps the catalog's.
    public var title: ((ChatAgentAction) -> String?)?
    /// The body of a tool the app draws itself (the Mac's `save_automation`); nil keeps the shared body.
    public var details: ((ChatAgentAction) -> AnyView?)?
    /// What the app draws in place of the decision row (the Mac's Inbox target button: stuck, creating).
    public var decisionOverride: ((ChatAgentAction) -> AnyView?)?
    /// The screen's answering side takes a `browser_grant` card's answer (`ChatApprovalAnswer.answer`). Off, the card
    /// offers Deny and says where to allow (the phone's Inbox: `inbox.act` carries no answer from it).
    public var answersBrowserGrant = false
    /// The screen is on the machine with the browser panel: a `browser_signin` card offers Done there, Cancel alone
    /// anywhere else.
    public var finishesBrowserSignin = false
    /// Opens the browser panel of the chat a `browser_signin` card came from (`BrowserCardProposal.instanceKey`); nil
    /// hides **Open the panel**.
    public var openBrowserPanel: ((ChatAgentAction) -> Void)?
    /// A card the app marks besides the one the running turn waits on (the Mac's actions under review).
    public var highlighted: ((ChatAgentAction) -> Bool)?

    public init(
        resolve: ((ChatApprovalPayload) -> ChatAgentAction?)? = nil,
        decide: @escaping (ChatAgentAction, ChatApprovalAnswer) -> Void = { _, _ in },
        state: ((ChatAgentAction) -> ChatApprovalState?)? = nil,
        approveAlways: ((ChatAgentAction) -> Void)? = nil,
        approveEdited: Bool = false,
        retry: ((ChatAgentAction) -> Void)? = nil,
        dismiss: ((ChatAgentAction) -> Void)? = nil,
        approveAll: ((_ turnID: String) -> Void)? = nil,
        reconnectSlack: ((Int64) async -> SlackReconnectOutcome)? = nil,
        reconnectSlackWaiting: ((Int64) -> AnyView?)? = nil,
        openDestination: ((AgentActionDestination) -> Void)? = nil,
        sessionHoldsCall: ((ChatAgentAction) -> Bool)? = nil,
        title: ((ChatAgentAction) -> String?)? = nil,
        details: ((ChatAgentAction) -> AnyView?)? = nil,
        decisionOverride: ((ChatAgentAction) -> AnyView?)? = nil,
        highlighted: ((ChatAgentAction) -> Bool)? = nil,
        resend: ((ChatAgentAction) -> Void)? = nil,
        workbenchName: ((Int64) -> String?)? = nil
    ) {
        self.resolve = resolve
        self.decide = decide
        self.state = state
        self.approveAlways = approveAlways
        self.approveEdited = approveEdited
        self.retry = retry
        self.dismiss = dismiss
        self.approveAll = approveAll
        self.reconnectSlack = reconnectSlack
        self.reconnectSlackWaiting = reconnectSlackWaiting
        self.openDestination = openDestination
        self.sessionHoldsCall = sessionHoldsCall
        self.title = title
        self.details = details
        self.decisionOverride = decisionOverride
        self.highlighted = highlighted
        self.resend = resend
        self.workbenchName = workbenchName
    }
}
