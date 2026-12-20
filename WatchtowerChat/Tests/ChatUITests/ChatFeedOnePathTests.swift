#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// Every chat scrolls the same way (spec 2026-12-20-chat-reading-place, C3 and C9): a message leaves a reader above the
/// end in place, their own send takes them to it.
@MainActor
final class ChatFeedOnePathTests: HostedFeedTestCase {
    private static let sent = ChatFeedProvisional(
        turn: ChatProvisionalTurn(clientKey: "k", text: "Sent", ownerMessageFloor: nil), caption: "Sending…"
    )

    /// The messages that start in view.
    private func inView(_ hosted: Hosted) -> [String: CGRect] {
        shown(hosted, from: 40, to: 590).filter { $0.key.hasPrefix("m") }
    }

    private func assertStays(_ before: [String: CGRect], in hosted: Hosted, _ name: String = "", line: UInt = #line) {
        XCTAssertFalse(before.isEmpty, "rows were in view \(name)", line: line)
        for (id, frame) in before {
            XCTAssertEqual(hosted.top(id) ?? .infinity, frame.minY, accuracy: 1, "\(id) \(name)", line: line)
        }
    }

    private func assertInView(_ id: String, in hosted: Hosted, line: UInt = #line) {
        let top = hosted.top(id) ?? .infinity
        // Under the window's title bar, above its bottom edge.
        XCTAssertTrue((20...hosted.window.frame.height).contains(top), "\(id) at \(top)", line: line)
    }

    // MARK: - A reader above the end

    func testANewMessageLeavesAReaderAboveTheEnd() throws {
        let feed = try open(.none, messages: Self.messages(1...60))
        scroll(feed, up: 600)
        let before = inView(feed)
        feed.source.messages.append(Self.reply(61, lines: 4))
        settle()
        assertStays(before, in: feed)
    }

    func testATurnOfSomeoneElseLeavesAReaderAboveTheEnd() throws {
        for follow in [Follow.none, .anchored, .embedded] {
            let feed = try open(follow, messages: Self.messages(1...60))
            scroll(feed, up: 600)
            let before = inView(feed)
            feed.source.isTurnRunning = true
            feed.source.live = 63
            feed.source.messages.append(ChatUIFixtures.message(62, role: "user", text: "From the other device"))
            settle()
            assertStays(before, in: feed, "\(follow)")
        }
    }

    func testAReaderAtTheEndFollowsATurnOfSomeoneElse() throws {
        for follow in [Follow.none, .anchored, .embedded] {
            let feed = try open(follow, messages: Self.messages(1...60))
            feed.source.isTurnRunning = true
            feed.source.live = 63
            feed.source.messages += [ChatUIFixtures.message(62, role: "user", text: "From the other device"),
                                     Self.reply(63, lines: 4)]
            settle()
            XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "\(follow)")
            assertInView("m63", in: feed)
        }
    }

    // MARK: - The reader's own send

    func testAnOwnSendGoesToItsBubble() throws {
        for follow in [Follow.none, .anchored] {
            let feed = try open(follow, messages: Self.messages(1...60))
            scroll(feed, up: 600)
            feed.source.provisional = Self.sent
            feed.source.ownSends += 1
            settle()
            // The bubble is the last thing of the feed.
            XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "\(follow)")
            assertInView("m60", in: feed)
        }
    }

    /// The Mac draws the bubble some time after the press: the press goes to the end, the bubble stays in view.
    func testABubbleDrawnLaterIsInViewToo() throws {
        let card = [Line(id: "card", height: 900)]
        for footer in [nil, card] {
            let feed = try open(messages: Self.messages(1...60), footer: footer)
            scroll(feed, up: 600)
            feed.source.ownSends += 1
            settle()
            XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
            feed.source.provisional = Self.sent
            settle()
            if footer == nil {
                XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
            } else {
                XCTAssertEqual(try XCTUnwrap(feed.top("card")), 600, accuracy: 60, "the bubble stands over the card")
            }
        }
    }

    /// Over a footer taller than the view, an own send whose line the host draws in it goes to the newest end.
    func testAnOwnSendOverATallFooterShowsTheNewestEnd() throws {
        for follow in [Follow.none, .anchored, .embedded] {
            let feed = try open(follow, messages: Self.messages(1...60), footer: [Line(id: "card", height: 900)])
            scroll(feed, up: 600)
            feed.source.footer = [Line(id: "card", height: 900), Line(id: "line", height: 60)]
            feed.source.ownSends += 1
            settle()
            XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "\(follow)")
            assertInView("line", in: feed)
        }
    }

    /// The bubble over a tall footer is not the newest end, yet its reply is what the reader waits for: it comes into
    /// view, unless they scrolled meanwhile.
    func testTheReplyToASendOverATallFooterComesIntoView() throws {
        for scrolls in [false, true] {
            let feed = try open(messages: Self.messages(1...60), footer: [Line(id: "card", height: 900)])
            scroll(feed, up: 600)
            feed.source.provisional = Self.sent
            feed.source.ownSends += 1
            settle()
            if scrolls { scroll(feed, up: 200) }
            let before = inView(feed)
            feed.source.provisional = nil
            feed.source.footer = nil
            feed.source.messages += [ChatUIFixtures.message(62, role: "user", text: "Sent"), Self.reply(63, lines: 4)]
            settle()
            if scrolls {
                assertStays(before, in: feed)
            } else {
                XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
            }
        }
    }

    /// The reader may take the feed in the first moment after their send: then the reply moves nothing.
    func testAScrollRightAfterASendKeepsItsPlace() throws {
        let feed = try open(messages: Self.messages(1...60), footer: [Line(id: "card", height: 900)])
        scroll(feed, up: 600)
        feed.source.provisional = Self.sent
        feed.source.ownSends += 1
        for _ in 0..<3 { step(feed, up: 0) }
        XCTAssertEqual(try XCTUnwrap(feed.top("card")), 600, accuracy: 60, "the bubble stands over the card")
        for _ in 0..<2 { step(feed, up: 100) }
        settle()
        let before = inView(feed)
        feed.source.provisional = nil
        feed.source.footer = nil
        feed.source.messages += [ChatUIFixtures.message(62, role: "user", text: "Sent"), Self.reply(63, lines: 4)]
        settle()
        assertStays(before, in: feed)
    }

    func testEveryPressThatSendsCounts() async {
        let client = FakeChatClient()
        let conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
        let composer = ChatComposerModel(conversation: conversation)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: Self.messages(1...4))))
        XCTAssertEqual(conversation.readerSignals(of: composer).ownSends, 0)
        XCTAssertEqual(conversation.readerSignals(of: composer).edits(), 0)

        composer.draft = "Typed"
        await composer.send()
        XCTAssertEqual(conversation.ownSends, 1, "send")
        await composer.sendFixed("A button's text")
        XCTAssertEqual(conversation.ownSends, 2, "sendFixed")
        _ = await composer.sendArtifactComments([1])
        XCTAssertEqual(conversation.ownSends, 3, "sendArtifactComments")
        await conversation.retry(3)
        XCTAssertEqual(conversation.ownSends, 4, "retry")
        await conversation.regenerate(3)
        XCTAssertEqual(conversation.ownSends, 5, "regenerate")
        await conversation.edit(2, text: "Other words")
        XCTAssertEqual(conversation.ownSends, 6, "edit")
        await conversation.continueStopped(3)
        XCTAssertEqual(conversation.ownSends, 7, "continue")
        XCTAssertEqual(conversation.readerSignals(of: composer).ownSends, 7)
        XCTAssertEqual(conversation.readerSignals(of: composer).edits(), 0)

        composer.draft = "  "
        await composer.send()
        XCTAssertEqual(conversation.ownSends, 7, "a press that sends nothing")
        conversation.stop()
    }

    // MARK: - A queued message

    private struct ConversationFeed: View {
        let conversation: ChatConversationModel
        let composer: ChatComposerModel
        let frames: Frames
        var body: some View {
            var context = conversation.feedContext(composer: composer, partActions: ChatPartActions())
            context.messageHeader = HostedFeedTestCase.marks(frames)
            return ChatFeedView(messages: conversation.messages, context: context,
                                reader: conversation.readerSignals(of: composer))
        }
    }

    func testAQueuedMessageThatGoesByItselfLeavesAReaderAboveTheEnd() async throws {
        for above in [true, false] {
            let client = FakeChatClient()
            let conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
            let composer = ChatComposerModel(conversation: conversation)
            let partial = ChatUIFixtures.message(61, text: "Writing", status: ChatMessageStatus.partial)
            conversation.store.apply(.snapshot(ChatUIFixtures.feed(
                messages: Self.messages(1...60) + [partial], lease: ChatFeed.Lease(owner: "desktop", turnID: "t61")
            )))
            composer.draft = "Queued"
            await composer.send()
            XCTAssertEqual(composer.queued.count, 1)

            let frames = Frames()
            let feed = try host(ConversationFeed(conversation: conversation, composer: composer, frames: frames), frames: frames)
            if above { scroll(feed, up: 600) }
            let before = inView(feed)
            client.respond { _ in
                .applied(.turn(ChatTurnStarted(userMessageID: 62, assistantMessageID: 63, turnID: "t63")))
            }
            let ended = Self.messages(1...60) + [ChatUIFixtures.message(61, text: "Done.")]
            conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: ended)))
            for _ in 0..<1_000 where !composer.queued.isEmpty { await Task.yield() }
            XCTAssertEqual(composer.queued.count, 0, "the message went")
            settle()
            if above { assertStays(before, in: feed, "its bubble") }
            conversation.store.apply(.snapshot(ChatUIFixtures.feed(
                messages: ended + [ChatUIFixtures.message(62, role: "user", text: "Queued"),
                                   ChatUIFixtures.message(63, text: "Writing", status: ChatMessageStatus.partial)],
                lease: ChatFeed.Lease(owner: "desktop", turnID: "t63")
            )))
            settle()
            XCTAssertEqual(conversation.ownSends, 0, "the reader pressed nothing")
            if above { assertStays(before, in: feed, "its row") } else { assertInView("m62", in: feed) }
            conversation.stop()
        }
    }

    // MARK: - Jump to latest

    /// The button as a screen reader finds it, when it is there.
    private func jumpButton(in hosted: Hosted) throws -> AnyObject? {
        func find(_ element: AnyObject) -> AnyObject? {
            if element.accessibilityRole?() == .button, element.accessibilityLabel?() == ChatFollowingScroll.jumpLabel {
                return element
            }
            return (element.accessibilityChildren?() ?? []).lazy.compactMap { find($0 as AnyObject) }.first
        }
        return find(try XCTUnwrap(hosted.window.contentView))
    }

    /// SwiftUI builds its accessibility tree only for a screen reader; with one it needs no window on screen.
    private func setScreenReader(_ on: Bool) {
        NSApplication.shared.perform(NSSelectorFromString("accessibilitySetValue:forAttribute:"),
                                     with: on as NSNumber, with: "AXEnhancedUserInterface")
    }

    func testJumpToLatestShowsAboveTheEndAndLeads() throws {
        setScreenReader(true)
        defer { setScreenReader(false) }
        for follow in [Follow.none, .anchored, .embedded] {
            let feed = try open(follow, messages: Self.messages(1...60))
            XCTAssertNil(try jumpButton(in: feed), "\(follow): at the end")
            scroll(feed, up: 600)
            feed.source.messages.append(Self.reply(61, lines: 4))
            settle()
            let button = try XCTUnwrap(try jumpButton(in: feed), "\(follow): above the end")
            XCTAssertEqual(button.accessibilityPerformPress?(), true, "\(follow)")
            // On a machine with no display the animation never runs, and the jump is made once its time is over.
            for _ in 0..<20 where feed.fromEnd > 1 { settle() }
            settle()
            XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "\(follow)")
            assertInView("m61", in: feed)
            XCTAssertNil(try jumpButton(in: feed), "\(follow): back at the end")
        }
    }

    /// The reader takes the feed back in the middle of the jump and ends where they began: that is their place.
    func testAJumpTheReaderTookBackIsNotMadeAgain() throws {
        setScreenReader(true)
        defer { setScreenReader(false) }
        let feed = try open(messages: Self.messages(1...60))
        scroll(feed, up: 600)
        let start = feed.fromEnd
        let button = try XCTUnwrap(try jumpButton(in: feed))
        XCTAssertEqual(button.accessibilityPerformPress?(), true)
        step(feed, up: -200)
        step(feed, up: start - feed.fromEnd)
        XCTAssertEqual(feed.fromEnd, start, accuracy: 1)
        for _ in 0..<4 { settle() }
        XCTAssertEqual(feed.fromEnd, start, accuracy: 1, "not led to the end")
    }

    // MARK: - The host's jump to the end

    func testAJumpOfTheHostGoesToTheEndAndFollows() throws {
        for follow in [Follow.none, .anchored, .embedded] {
            for focus in [nil, Int64(20)] {
                let name = "\(follow), focus \(focus ?? 0)"
                let feed = try open(follow, messages: Self.messages(1...60))
                feed.source.focus = focus
                settle()
                if focus == nil { scroll(feed, up: 600) }
                XCTAssertGreaterThan(feed.fromEnd, 500, name)
                for lines in [4, 12] {
                    feed.source.focus = nil
                    feed.source.jumpToEnd += 1
                    settle()
                    XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, name)
                    feed.source.messages.removeAll { $0.id == 61 }
                    feed.source.messages.append(Self.reply(61, lines: lines))
                    settle()
                    feed.source.messages[60] = Self.reply(61, lines: lines + 4)
                    settle()
                    XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "\(name): follows the answer")
                    // Every new value is a jump.
                    scroll(feed, up: 600)
                }
            }
        }
    }

    /// The counter is the host's, not the chat's: what it stood at when the feed came, or a chat's change, is no jump.
    func testTheFirstValueAndAnotherChatAreNoJump() throws {
        let source = Source(), frames = Frames()
        source.messages = Self.messages(1...60)
        source.focus = 20
        source.jumpToEnd = 3
        let feed = try host(Feed(source: source, follow: .anchored, frames: frames), source: source, frames: frames)
        XCTAssertGreaterThan(feed.fromEnd, 500, "at the focused message")
        assertInView("m20", in: feed)

        source.conversation = 2
        source.messages = Self.messages(101...160)
        source.focus = 120
        source.jumpToEnd = 4
        settle()
        XCTAssertGreaterThan(feed.fromEnd, 500, "at the other chat's focused message")
        assertInView("m120", in: feed)
    }

    // MARK: - What the plain path had

    func testAShortMainChatSitsAtTheBottom() throws {
        let feed = try open(.none, messages: Self.messages(1...2))
        let last = try XCTUnwrap(feed.top("m2"))
        XCTAssertGreaterThan(last, 480, "the last row ends at the view's bottom margin")
        XCTAssertLessThan(last, feed.window.frame.height)
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
    }

    func testAFocusNotLoadedYetIsWaitedFor() throws {
        let feed = try open(messages: Self.messages(61...120))
        var applied = 0
        feed.source.onFocusApplied = { applied += 1 }
        feed.source.focus = 5
        settle()
        XCTAssertEqual(applied, 0, "message 5 is not loaded")
        feed.source.messages = Self.messages(1...120)
        settle()
        assertInView("m5", in: feed)
        XCTAssertEqual(applied, 1)
        feed.source.messages.append(Self.reply(121, lines: 4))
        settle()
        assertInView("m5", in: feed)
        XCTAssertEqual(applied, 1, "once")
    }

    // MARK: - Typing

    /// Counts the runs of a host's body and of the feed's: the feed asks for each row's header as it lays its rows out.
    private final class Runs {
        var host = 0
        var rows = 0
    }

    private struct CountingHost: View {
        let conversation: ChatConversationModel
        let composer: ChatComposerModel
        let runs: Runs
        var body: some View {
            runs.host += 1
            var context = conversation.feedContext(composer: composer, partActions: ChatPartActions())
            context.messageHeader = { [runs] _ in
                runs.rows += 1
                return nil
            }
            return ChatFeedView(messages: conversation.messages, context: context,
                                reader: conversation.readerSignals(of: composer))
        }
    }

    func testTypingRunsNeitherTheHostsBodyNorTheFeeds() throws {
        let conversation = ChatConversationModel(client: FakeChatClient(), conversationID: 7, clock: ManualClock())
        let composer = ChatComposerModel(conversation: conversation)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: Self.messages(1...60))))
        let runs = Runs()
        _ = try host(CountingHost(conversation: conversation, composer: composer, runs: runs), frames: Frames())
        XCTAssertGreaterThan(runs.host, 0)
        XCTAssertGreaterThan(runs.rows, 0)
        (runs.host, runs.rows) = (0, 0)
        for letter in "Hello" {
            composer.typedDraft += String(letter)
            settle()
        }
        XCTAssertEqual(composer.edits, 5)
        XCTAssertEqual(runs.host, 0, "host")
        XCTAssertEqual(runs.rows, 0, "feed")
        XCTAssertEqual(conversation.readerSignals(of: composer).edits(), 5)
        // The counter does count.
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: Self.messages(1...61))))
        settle()
        XCTAssertGreaterThan(runs.host, 0)
        XCTAssertGreaterThan(runs.rows, 0)
        conversation.stop()
    }

    func testADraftPutBackIsNotTyping() async {
        let client = FakeChatClient()
        let conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
        let composer = ChatComposerModel(conversation: conversation)
        composer.draft = "Restored on opening"
        XCTAssertEqual(composer.edits, 0)
        composer.typedDraft = "Restored on opening!"
        XCTAssertEqual(composer.edits, 1, "a typed letter")
        XCTAssertEqual(composer.draft, "Restored on opening!")
        composer.typedDraft = "Restored on opening!"
        XCTAssertEqual(composer.edits, 1, "the field wrote back what it has")
        composer.draft = "Another chat's draft"
        XCTAssertEqual(composer.edits, 1, "a chat switch")

        let question = ChatUIFixtures.message(3, role: "user", text: "Q")
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(
            messages: [question, ChatUIFixtures.message(4, status: ChatMessageStatus.partial)],
            lease: ChatFeed.Lease(owner: "desktop", turnID: "t4")
        )))
        composer.draft = "Queued"
        await composer.send()
        XCTAssertEqual(composer.queued.count, 1)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(
            messages: [question, ChatUIFixtures.message(4, status: ChatMessageStatus.error)]
        )))
        for _ in 0..<1_000 where composer.draft.isEmpty { await Task.yield() }
        XCTAssertEqual(composer.draft, "Queued", "the queue came back")
        XCTAssertEqual(composer.edits, 1)
        XCTAssertEqual(conversation.readerSignals(of: composer).edits(), 1)
        conversation.stop()
    }
}
#endif
