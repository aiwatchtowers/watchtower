import ChatUI
import ChatWire
import SwiftUI
import WatchtowerInterface
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A chat's built-in call on the phone (#2595, mockup §5): the shared card with Allow / Allow always “…” / Deny,
/// answered as `chat_action_answer` (`always` with Allow always), "Approve on the Mac" without the `permissions` grant,
/// and the rule outcome read back on an Inbox card.
@MainActor
final class BuiltinCallCardTests: XCTestCase {
    private var sleeper: TickSleeper!
    private var recorder: RecordingChatSender!
    private var center: ChatsCenter!

    private static let args = #"{"tool":"Bash","input":{"command":"git log -5"},"cwd":"/work/acme","#
        + #""always_label":"Allow always “git log”","reason":"runs a command"}"#
    private let action = ChatFeed.Action(
        id: 41, tool: BuiltinCallProposal.tool, title: "Run a command", argsDisplay: BuiltinCallCardTests.args,
        argsSHA256: "abc123", status: "pending", external: true, argsComplete: true
    )

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
        center = ChatFixture.center(recorder, sleeper: sleeper)
        var snapshot = center.snapshot
        snapshot.feeds[7] = ChatFixture.entry(ChatFixture.feed(messages: [ChatFixture.message(1, "user")], actions: [action]))
        center.apply(snapshot)
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    private var shown: ChatAgentAction { ChatAgentAction(payload: ChatApprovalPayload(action: action)) }

    func testAllowAlwaysSendsApproveWithAlways() async throws {
        XCTAssertEqual(AgentActionCard.builtinButtons(for: shown, proposal: BuiltinCallProposal(action: shown), canAlways: true),
                       [.deny, .allowAlways("Allow always “git log”"), .allow])
        try await answer(.approveAlways)
        XCTAssertEqual(try recorder.params(ChatActionAnswerParams.self),
                       [ChatActionAnswerParams(actionID: 41, decision: .approve, argsSHA256: "abc123", always: true)])
    }

    func testPlainAllowSendsNoAlways() async throws {
        try await answer(.approve)
        XCTAssertEqual(try recorder.params(ChatActionAnswerParams.self).first?.always, nil)
    }

    /// Sends `decision` and lets the hub apply it (the answer waits for the hub's reply).
    private func answer(_ decision: ChatApprovalDecision) async throws {
        let shown = shown
        let sent = Task { await center.client.decide(shown, decision, permissions: true) }
        try await poll({ (try? self.recorder.params(ChatActionAnswerParams.self).count) == 1 }, "answer")
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(1), kind: .chatActionAnswer, entityID: nil,
                                        createdAt: ChatFixture.now)
        echo.status = .applied
        center.receiveApplied(echo)
        await sent.value
    }

    func testGrantOffSaysApproveOnTheMac() async throws {
        let card = center.client.approvalCard(ChatApprovalPayload(action: action), permissions: false, host: .mac)
        XCTAssertFalse(card.state.showsButtons)
        XCTAssertEqual(card.state.line, "Approve on the Mac")
        await center.client.decide(shown, .approveAlways, permissions: false)
        XCTAssertTrue(recorder.sent.isEmpty, "nothing goes without the grant")
    }

    /// No rule on the card (a compound command, credentials, a clipped payload): Allow always is never sent.
    func testNoRuleNoAlways() {
        let compound = ChatAgentAction(id: 42, tool: BuiltinCallProposal.tool, external: true,
                                       argsJSON: #"{"tool":"Bash","input":{"command":"a; b"},"cwd":"/w"}"#,
                                       argsStored: false, argsSHA256: "d", argsComplete: true)
        XCTAssertFalse(RelayChatClient.mayAnswer(compound, .approveAlways, retryDismiss: false))
        XCTAssertTrue(RelayChatClient.mayAnswer(compound, .approve, retryDismiss: false))
        let clipped = ChatAgentAction(id: 43, tool: BuiltinCallProposal.tool, external: true,
                                      argsJSON: #"{"tool":"Write","input":{"file_path":"/w/a","content":"aaa…"#,
                                      argsStored: false, argsSHA256: "d", argsComplete: false)
        XCTAssertFalse(RelayChatClient.mayAnswer(clipped, .approveAlways, retryDismiss: false))
        XCTAssertEqual(RelayChatClient.wire(.approveAlways), .approve)
    }

    /// Board #1237: Reject on a failed row that waits on a Retry goes only to a hub that takes Retry and Dismiss
    /// (`chat_actions`); a settled failure, a no-retry tool's or a session call's failure never; a pending one always.
    func testRejectOfAFailedRowOnlyToAHubThatTakesIt() {
        func failed(_ tool: String, dismissedAt: String = "") -> ChatAgentAction {
            ChatAgentAction(id: 50, tool: tool, external: true, argsJSON: "{}", argsStored: false, argsSHA256: "d",
                            status: "failed", error: "boom", dismissedAt: dismissedAt)
        }
        let retryable = failed("create_jira_issue")
        XCTAssertTrue(RelayChatClient.mayAnswer(retryable, .reject, retryDismiss: true))
        XCTAssertFalse(RelayChatClient.mayAnswer(retryable, .reject, retryDismiss: false), "an older hub never asked")
        XCTAssertFalse(RelayChatClient.mayAnswer(failed("create_jira_issue", dismissedAt: "2026-12-08T09:00:00Z"),
                                                 .reject, retryDismiss: true), "a settled failure")
        XCTAssertFalse(RelayChatClient.mayAnswer(failed("propose_inbox_route"), .reject, retryDismiss: true))
        XCTAssertFalse(RelayChatClient.mayAnswer(failed(BuiltinCallProposal.tool), .reject, retryDismiss: true))
        XCTAssertFalse(RelayChatClient.mayAnswer(failed(ConnectorCallProposal.tool), .reject, retryDismiss: true))
        let pending = ChatAgentAction(id: 51, tool: "create_jira_issue", argsJSON: "{}")
        XCTAssertTrue(RelayChatClient.mayAnswer(pending, .reject, retryDismiss: false))

        let newer = ChatConversationView.approvals(client: center.client, permissions: true, host: .mac, retryDismiss: true,
                                                   runningTurnID: nil)
        XCTAssertTrue(newer.rejectsFailures)
        let older = ChatConversationView.approvals(client: center.client, permissions: true, host: .mac, retryDismiss: false,
                                                   runningTurnID: nil)
        XCTAssertFalse(older.rejectsFailures, "the card draws no Reject on a failed row for an older hub")
    }

    /// The Inbox card carries the rule outcome (`rule_saved`, `rule_error`) as the result keys the shared card reads.
    func testInboxCardReadsTheRuleOutcome() {
        var approval = Approval(tool: BuiltinCallProposal.tool, title: "", summary: "", argsSHA256: "s", status: "approved",
                                error: "", proposer: "", reason: "", editOnMac: false, recipient: "", target: "", targetNote: "",
                                targetUntil: "", superseded: false, disclosure: "", recipeText: "", diff: [],
                                recipeClipped: false, argsDisplay: Self.args, argsComplete: true, external: true)
        approval.ruleSaved = true
        XCTAssertEqual(ChatAgentAction.ruleOutcomeJSON(approval), #"{"rule":"saved"}"#)
        approval.ruleSaved = nil
        approval.ruleError = "disk full"
        approval.status = "applied"
        var card = DemoSeed.Inbox.approvalCards(now: Date())[0]
        card.approval = approval
        let action = ChatAgentAction(inboxCard: card)
        XCTAssertEqual(AgentActionCard.builtinLines(for: action, proposal: BuiltinCallProposal(action: action),
                                                    diffShown: false, cutNote: ""),
                       [.init(.plain, "Allowed once — the rule was not saved: disk full")])
        XCTAssertEqual(ChatAgentAction.ruleOutcomeJSON(nil), "")
    }

    // MARK: - The brief's card tests, on the phone's own path (relay payload → ChatAgentAction; no local home)

    private func relayed(
        _ tool: String,
        _ input: String,
        extra: String = "",
        status: String = "pending",
        result: [String: String] = [:]
    ) -> ChatAgentAction {
        let args = #"{"tool":"\#(tool)","input":\#(input),"cwd":"/work/acme"\#(extra)}"#
        let feedAction = ChatFeed.Action(id: 44, tool: BuiltinCallProposal.tool, title: "", argsDisplay: args, argsSHA256: "s",
                                         status: status, external: true, result: result, argsComplete: true)
        return ChatAgentAction(payload: ChatApprovalPayload(action: feedAction))
    }

    private func phoneLines(_ action: ChatAgentAction, diffShown: Bool = false) -> [AgentActionCard.BuiltinLine] {
        AgentActionCard.builtinLines(for: action, proposal: BuiltinCallProposal(action: action), diffShown: diffShown, cutNote: "cut")
    }

    private func phoneButtons(_ action: ChatAgentAction) -> [AgentActionCard.BuiltinButton] {
        AgentActionCard.builtinButtons(for: action, proposal: BuiltinCallProposal(action: action), canAlways: true)
    }

    func testEditCardShowsDiffStatAndExpandsDiff() {
        let edit = relayed("Edit", #"{"file_path":"Sources/App/Config.swift","old_string":"a\nb","new_string":"a\nB1\nB2\nB3"}"#,
                           extra: #","always_label":"Allow edits in acme always""#)
        XCTAssertEqual(AgentActionCard.builtinTitle(for: edit, proposal: BuiltinCallProposal(action: edit)), "Edit a file")
        // The phone has no Mac home: the folder stays as the tower sent it.
        XCTAssertEqual(phoneLines(edit), [.init(.plain, "Sources/App/Config.swift"), .init(.diffStat, "(+3 −1)"),
                                          .init(.secondary, "in /work/acme")])
        XCTAssertEqual(phoneLines(edit, diffShown: true)[2], .init(.diff, " a\n-b\n+B1\n+B2\n+B3"))
        XCTAssertEqual(phoneButtons(edit), [.deny, .allowAlways("Allow edits in acme always"), .allow])
    }

    func testReadCardTitleAndAlwaysLabel() {
        let read = relayed("Read", #"{"file_path":"/Users/owner/Projects/other/README.md"}"#,
                           extra: #","always_label":"Allow reads in ~/Projects/other always""#)
        XCTAssertEqual(AgentActionCard.builtinTitle(for: read, proposal: BuiltinCallProposal(action: read)),
                       "Read outside this chat's folder")
        XCTAssertEqual(phoneButtons(read), [.deny, .allowAlways("Allow reads in ~/Projects/other always"), .allow])
    }

    func testCredentialsLineHidesAlways() {
        let secret = relayed("Bash", #"{"command":"cat ~/.config/watchtower/config.yaml"}"#,
                             extra: #","always_label":"Allow any “cat” command always","touches_credentials":true"#)
        XCTAssertEqual(phoneButtons(secret), [.deny, .allow])
        XCTAssertTrue(phoneLines(secret).contains(.init(.warning, "Touches Watchtower's or the assistant's credentials.")))
        XCTAssertFalse(RelayChatClient.mayAnswer(secret, .approveAlways, retryDismiss: false))
    }

    func testRuleErrorClosedLine() {
        let once = relayed("Bash", #"{"command":"git log"}"#, extra: #","always_label":"Allow always “git log”""#,
                           status: "applied", result: ["rule_error": "adding chat tool rule: disk full", "result": "x"])
        XCTAssertEqual(phoneLines(once), [.init(.plain, "Allowed once — the rule was not saved: adding chat tool rule: disk full")])
    }

    /// The pending card draws on iOS with its buttons stacked: Allow, Allow always “…”, then Deny (mockup §3).
    func testPendingCardRendersStacked() {
        XCTAssertTrue(AgentActionCard.builtinButtonsStacked, "the phone stacks Allow, Allow always, Deny")
        let services = ChatConversationView.approvals(client: center.client, permissions: true, host: .mac, retryDismiss: true,
                                                      runningTurnID: nil, builtinAlways: true)
        XCTAssertNotNil(services.approveAlways)
        let view = AgentActionCard(action: shown, services: services).environment(\.chatUIStyle, PhoneChatStyle()).frame(width: 393)
        XCTAssertNotNil(ImageRenderer(content: view).uiImage)
    }

    /// An older hub (no `builtin_always` in its heartbeat) is never offered Allow always in a chat (#2595 fix round 1).
    func testOlderHubOffersNoAllowAlways() {
        let older = ChatConversationView.approvals(client: center.client, permissions: true, host: .mac, retryDismiss: true,
                                                   runningTurnID: nil)
        XCTAssertNil(older.approveAlways)
        XCTAssertEqual(AgentActionCard.builtinButtons(for: shown, proposal: BuiltinCallProposal(action: shown),
                                                      canAlways: older.approveAlways != nil), [.deny, .allow])
        XCTAssertFalse(HeartbeatCapabilities(chat: "on").builtinAlwaysOn)
        XCTAssertTrue(HeartbeatCapabilities(chat: "on", builtinAlways: "on").builtinAlwaysOn)
    }

    /// Allow and Allow always on one card are two presses (#2595 fix round 1): after Allow failed on the way, Allow
    /// always is its own request, never the failed Allow's retry.
    func testPressKeyCarriesTheMode() {
        let allow = ActRequest(requestID: "a", target: "a41", verb: .approval, params: ActParams(approvalVerb: .approve, argsSHA256: "s"))
        let always = ActRequest(requestID: "b", target: "a41", verb: .approval,
                                params: ActParams(approvalVerb: .approve, argsSHA256: "s", always: true))
        XCTAssertNotEqual(InboxPress.key(of: allow), InboxPress.key(of: always))
        XCTAssertEqual(InboxPress.row(of: allow), InboxPress.row(of: always), "one card")
    }

    /// An Allow always whose rule was not saved answers with a note; the phone shows it though the card leaves the
    /// list, until it is closed (#2595 fix round 1).
    func testRuleNotSavedNoteShows() async throws {
        let inbox = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date())))
        let press = ActRequest(requestID: "late", target: DemoSeed.Inbox.slackProposal, verb: .approval,
                               params: ActParams(approvalVerb: .approve, argsSHA256: "args-101", always: true))
        var echo = ActionRequestPayload(id: "act-late", kind: .inboxAct, entityID: nil, params: try HubTransport.wireParams(press),
                                        createdAt: Date(), deviceID: "phone")
        echo.status = .applied
        echo.result = ["status": .string("approved"), "note": .string("Allowed once — the rule was not saved: disk full")]
        XCTAssertNil(inbox.notice)
        inbox.receiveApplied(echo)
        XCTAssertEqual(inbox.notice, "Allowed once — the rule was not saved: disk full")
        XCTAssertTrue(inbox.hidden.isHidden(DemoSeed.Inbox.slackProposal), "the card leaves the list")
        XCTAssertNotNil(ImageRenderer(content: InboxNoticeLine(center: inbox).frame(width: 393)).uiImage)
        inbox.dismissNotice()
        XCTAssertNil(inbox.notice)
        XCTAssertNil(InboxPress.note(try JSONEncoder().encode(ActResult(status: "approved"))), "no note, no notice")
    }
}
