import ChatUI
import ChatWire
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

    /// The Inbox card carries the rule outcome (`rule_saved`, `rule_error`) as the result keys the shared card reads.
    func testInboxCardReadsTheRuleOutcome() {
        var approval = Approval(tool: BuiltinCallProposal.tool, title: "", summary: "", argsSHA256: "s", status: "approved",
                                error: "", proposer: "", reason: "", editOnMac: false, target: "", targetNote: "",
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
}
