import ChatWire
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// The field without the text on its way (`ChatComposerModel.hidesSentDraft`, the iPhone's Watchman chat): the model
/// keeps the whole draft until the echo is applied (CHAT-01), the field shows only what is not on its way.
@MainActor
final class ChatComposerSentPartTests: XCTestCase {
    private var client: FakeChatClient!
    private var conversation: ChatConversationModel!
    private var composer: ChatComposerModel!

    override func setUp() async throws {
        client = FakeChatClient()
        conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
        composer = ChatComposerModel(conversation: conversation)
        composer.hidesSentDraft = true
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [ChatUIFixtures.message(1, text: "Hi.")])))
    }

    override func tearDown() async throws {
        conversation.stop()
    }

    nonisolated private static let started = ChatEcho.applied(.turn(
        ChatTurnStarted(userMessageID: 3, assistantMessageID: 4, turnID: "t4")
    ))

    private func sendHeld(_ text: String, gate: Gate, echo: ChatEcho = started) async -> Task<Bool, Never> {
        client.respond { _ in
            await gate.wait()
            return echo
        }
        composer.typedDraft = text
        let send = Task { await composer.send() }
        _ = await client.nextOp()
        return send
    }

    func testTheFieldIsEmptyWhileTheModelKeepsTheText() async {
        let gate = Gate(), quote = ChatQuoteDraft(quote: "said", comment: "")
        composer.quotes = [quote]
        let send = await sendHeld("Hello", gate: gate)
        XCTAssertEqual(composer.typedDraft, "")
        XCTAssertEqual(composer.shownQuotes, [], "its quotes went with it")
        XCTAssertEqual(composer.draft, "Hello", "CHAT-01")
        XCTAssertEqual(composer.quotes, [quote])
        await gate.release()
        _ = await send.value
        XCTAssertEqual(composer.draft, "")
        XCTAssertEqual(composer.quotes, [])
    }

    func testWithoutTheOptionTheFieldShowsTheText() async {
        composer.hidesSentDraft = false
        let gate = Gate()
        let send = await sendHeld("Hello", gate: gate)
        XCTAssertEqual(composer.typedDraft, "Hello")
        await gate.release()
        _ = await send.value
    }

    func testTextTypedDuringTheSendStaysExactly() async {
        let gate = Gate()
        let send = await sendHeld("One\n", gate: gate)
        composer.typedDraft = "One\n"
        XCTAssertEqual(composer.typedDraft, "One\n", "the same words again are the reader's, not the part on its way")
        composer.typedDraft = "  next\n"
        XCTAssertEqual(composer.draft, "One\n\n  next\n")
        await gate.release()
        _ = await send.value
        XCTAssertEqual(composer.draft, "  next\n", "nothing is trimmed under the reader's cursor")
        XCTAssertEqual(composer.typedDraft, "  next\n")
    }

    func testARefusalPutsTheSentTextBeforeTheTypedOne() async {
        let gate = Gate()
        let send = await sendHeld("First", gate: gate, echo: .refused(code: "invalid", message: "No."))
        composer.typedDraft = "Second"
        await gate.release()
        _ = await send.value
        XCTAssertEqual(composer.typedDraft, "First\nSecond")
        XCTAssertEqual(composer.line, "No.")
    }

    /// Typing and erasing during a send changes nothing of what went: a lost answer is repeated under the same key.
    func testTypingAndErasingDuringTheSendKeepsItsKey() async {
        let gate = Gate()
        let send = await sendHeld("Hello", gate: gate, echo: .refused(code: ChatConversationModel.unreachableCode, message: ""))
        composer.typedDraft = "x"
        composer.typedDraft = ""
        await gate.release()
        _ = await send.value
        XCTAssertEqual(composer.typedDraft, "Hello")
        await composer.send()
        let keys = client.ops.compactMap { op -> String? in
            if case let .turn(request) = op { return request.clientKey }
            return nil
        }
        XCTAssertEqual(keys.count, 2)
        XCTAssertEqual(Set(keys).count, 1)
    }

    /// A shell's text put into the field meanwhile is not cut by the part.
    func testAFieldChangedUnderTheSendShowsWhole() async {
        let gate = Gate()
        let send = await sendHeld("Hello", gate: gate)
        composer.draft = "Hello again"
        XCTAssertEqual(composer.typedDraft, "Hello again")
        await gate.release()
        _ = await send.value
    }

    /// A quote on its way is not shown, so the field does not ask about it.
    func testThePlaceholderReadsTheShownQuotes() async {
        let gate = Gate()
        composer.quotes = [ChatQuoteDraft(quote: "said", comment: "")]
        XCTAssertEqual(composer.placeholder, ChatComposerModel.quotePlaceholder)
        let send = await sendHeld("Hello", gate: gate)
        XCTAssertEqual(composer.placeholder, ChatComposerModel.followUpPlaceholder)
        composer.quotes.append(ChatQuoteDraft(quote: "another", comment: ""))
        XCTAssertEqual(composer.placeholder, ChatComposerModel.quotePlaceholder)
        await gate.release()
        _ = await send.value
    }

    /// The length cap is the next message's: the part on its way does not count.
    func testTheCapCountsOnlyTheTypedText() async {
        let gate = Gate()
        let long = String(repeating: "a", count: 20_000)
        let send = await sendHeld(long, gate: gate)
        composer.typedDraft = long
        XCTAssertTrue(composer.fits, "two messages, each within the cap")
        XCTAssertEqual(composer.sendText, long)
        XCTAssertNil(composer.statusNotice)
        composer.typedDraft = long + long
        XCTAssertFalse(composer.fits)
        await gate.release()
        _ = await send.value
    }

    /// The part of a send another composer made (a relaunch, a chat opened again), told by the shell.
    func testAShellHidesAPartAndGivesItBack() {
        composer.draft = "Sent\nTyped"
        composer.hideSent(ChatSentPart(key: "k", text: "Sent"))
        XCTAssertEqual(composer.typedDraft, "Typed")
        composer.hideSent(nil)
        XCTAssertEqual(composer.typedDraft, "Sent\nTyped")
    }
}
