import ChatUI
import ChatWire
import SwiftUI
import WatchtowerInterface
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The agent browser's chat cards on the phone (#3215, mockup states 9 and 10): a grant card is answered whole as
/// `chat_action_answer` with `answer`, a sign-in card can only be cancelled, and an older hub's refusal keeps the card.
@MainActor
final class BrowserCardTests: XCTestCase {
    private var sleeper: TickSleeper!
    private var recorder: RecordingChatSender!
    private var center: ChatsCenter!

    private static func action(_ tool: String, status: String = "pending", complete: Bool = true) -> ChatFeed.Action {
        ChatFeed.Action(
            id: 41, tool: tool, title: "", argsDisplay: complete
                ? #"{"hosts":["app.example.com"],"instance_key":"chat:7","reason":"check the invoice export"}"# : #"{"hosts":["app.ex…"#,
            argsSHA256: "abc123", status: status, external: false, argsComplete: complete
        )
    }

    private func shown(_ tool: String, status: String = "pending", complete: Bool = true) -> ChatAgentAction {
        ChatAgentAction(payload: ChatApprovalPayload(action: Self.action(tool, status: status, complete: complete)))
    }

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
        center = ChatFixture.center(recorder, sleeper: sleeper)
        feed(Self.action("browser_grant"))
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    private func feed(_ action: ChatFeed.Action) {
        var snapshot = center.snapshot
        snapshot.feeds[7] = ChatFixture.entry(ChatFixture.feed(messages: [ChatFixture.message(1, "user")], actions: [action]))
        center.apply(snapshot)
    }

    private var services: ChatApprovalServices {
        ChatConversationView.approvals(client: center.client, permissions: true, host: .mac, retryDismiss: true, runningTurnID: nil)
    }

    private func buttons(_ action: ChatAgentAction, _ services: ChatApprovalServices) -> [AgentActionCard.BrowserButton] {
        AgentActionCard.browserButtons(for: action, proposal: BrowserCardProposal(action: action), services: services)
    }

    private func answer(_ option: BrowserCardProposal.Option, sites: String? = nil) throws -> BrowserCardAnswer {
        try XCTUnwrap(BrowserCardProposal(action: shown("browser_grant"))?.answer(option, sites: sites))
    }

    private func echo(_ edit: (inout ActionRequestPayload) -> Void) {
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(1), kind: .chatActionAnswer, entityID: nil,
                                        createdAt: ChatFixture.now)
        edit(&echo)
        center.receiveApplied(echo)
    }

    /// The hub's refusal, as the outbox's failed row brings it.
    private func refuse(_ reason: ActionReason, _ message: String) {
        var snapshot = center.snapshot
        snapshot.failures = [RecordingChatSender.actionID(1): ChatActionFailure(reason: reason, message: message)]
        center.apply(snapshot)
    }

    private func sentAnswer() async throws {
        try await poll({ (try? self.recorder.params(ChatActionAnswerParams.self).count) == 1 }, "answer")
    }

    func testSigninCardPhoneCancelOnly() async throws {
        let signin = shown("browser_signin")
        XCTAssertEqual(buttons(signin, services), [.reject])
        XCTAssertEqual(AgentActionCard.browserHint(for: signin, services: services, hostText: .phone("Acme")), "Sign in on your Mac")
        XCTAssertFalse(RelayChatClient.mayAnswer(signin, .answer(.signinDone), retryDismiss: true))
        XCTAssertFalse(RelayChatClient.mayAnswer(signin, .approve, retryDismiss: true))
        XCTAssertTrue(RelayChatClient.mayAnswer(signin, .reject, retryDismiss: true))
        feed(Self.action("browser_signin"))
        services.decide(signin, .reject)
        try await sentAnswer()
        XCTAssertEqual(try recorder.params(ChatActionAnswerParams.self),
                       [ChatActionAnswerParams(actionID: 41, decision: .reject, argsSHA256: "abc123")])
        echo { $0.status = .applied }
    }

    func testGrantCardSendsTheOptionAndSites() async throws {
        XCTAssertEqual(buttons(shown("browser_grant"), services),
                       [.allow(.savedLogins), .allow(.chromeCookies), .allow(.firefoxCookies), .allow(.noCookies), .reject])
        let answer = try answer(.noCookies, sites: "example.net")
        services.decide(shown("browser_grant"), .answer(answer))
        try await sentAnswer()
        XCTAssertEqual(try recorder.params(ChatActionAnswerParams.self),
                       [ChatActionAnswerParams(actionID: 41, decision: .approve, argsSHA256: "abc123", answer: answer)])
        echo { $0.status = .applied }
    }

    /// Never a bare approve, a card cut on the way or a settled one: nothing leaves the phone.
    func testWhatThePhoneNeverSends() throws {
        let answer = ChatApprovalDecision.answer(try answer(.savedLogins))
        XCTAssertFalse(RelayChatClient.mayAnswer(shown("browser_grant"), .approve, retryDismiss: true))
        XCTAssertFalse(RelayChatClient.mayAnswer(shown("browser_grant", complete: false), answer, retryDismiss: true))
        XCTAssertFalse(RelayChatClient.mayAnswer(shown("browser_grant", status: "applied"), answer, retryDismiss: true))
        XCTAssertFalse(RelayChatClient.mayAnswer(shown("create_target"), answer, retryDismiss: true))
        XCTAssertTrue(RelayChatClient.mayAnswer(shown("browser_grant"), answer, retryDismiss: true))
        XCTAssertEqual(buttons(shown("browser_grant", complete: false), services), [.reject])
    }

    /// A hub from before the answer ignores it and refuses the bare approve: the card says so and keeps its options.
    func testOlderHubRefusesAndTheCardStays() async throws {
        let grant = shown("browser_grant")
        let sent = Task { await center.client.decide(grant, .answer(try self.answer(.savedLogins)), permissions: true) }
        try await sentAnswer()
        refuse(.conflict, "pick one of the card's options in Watchtower on the Mac, or reject the card")
        try await sent.value
        let state = center.client.approvalCard(grant, permissions: true, host: .mac).state
        XCTAssertEqual(state.line, "pick one of the card's options in Watchtower on the Mac, or reject the card")
        XCTAssertTrue(state.canAnswer)
        XCTAssertEqual(buttons(grant, services).count, 5)
    }

    /// A second tap while the first is on its way, then the Mac's answer arriving: one request, and a settled card.
    func testSecondTapAndAnsweredOnTheMac() async throws {
        let grant = shown("browser_grant")
        let sent = Task { await center.client.decide(grant, .answer(try self.answer(.savedLogins)), permissions: true) }
        try await sentAnswer()
        XCTAssertFalse(center.client.approvalCard(grant, permissions: true, host: .mac).canAnswer)
        await center.client.decide(grant, .answer(try answer(.noCookies)), permissions: true)
        await center.client.decide(grant, .reject, permissions: true)
        XCTAssertEqual(try recorder.params(ChatActionAnswerParams.self).count, 1)

        feed(Self.action("browser_grant", status: "applied"))
        refuse(.notPending, "already answered")
        try await sent.value
        let settled = shown("browser_grant", status: "applied")
        XCTAssertEqual(buttons(settled, services), [])
        XCTAssertNil(center.client.approvalCard(settled, permissions: true, host: .mac).state.line, "no stale refusal")
        XCTAssertEqual(BrowserCardProposal.statusLabel(for: settled), "Allowed")
    }

    /// The agent's call ended: the withdrawn card offers nothing, not even Dismiss.
    func testWithdrawnCardOffersNothing() {
        let closed = ChatAgentAction(id: 41, tool: "browser_grant", argsJSON: "{}", argsStored: false, argsSHA256: "d", status: "failed",
                                     error: "the agent no longer asks for this", dismissedAt: "2026-12-18T10:00:00Z")
        XCTAssertEqual(buttons(closed, services), [])
        XCTAssertEqual(AgentActionCard.settledOffer(for: closed), .none)
        XCTAssertFalse(RelayChatClient.mayAnswer(closed, .reject, retryDismiss: true))
    }

    /// The Inbox sends no answer (`inbox.act` there carries no patch): Deny alone, and where to allow.
    func testInboxCardOffersDenyAlone() async throws {
        let inbox = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date())))
        let services = InboxApprovalCard.services(
            center: inbox, card: DemoSeed.Inbox.approvalCards(now: Date())[0], grants: .all,
            hubAway: false, hubName: "mac", now: Date()
        )
        XCTAssertEqual(buttons(shown("browser_grant"), services), [.reject])
        XCTAssertEqual(AgentActionCard.browserHint(for: shown("browser_grant"), services: services, hostText: .phone("Studio")),
                       "To allow, answer in the agent's chat or on Studio.")
        XCTAssertEqual(buttons(shown("browser_signin"), services), [.reject])
    }
}
