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
            // By the clock: what moves within a moment of the send is the feed's own landing.
            RunLoop.main.run(until: Date().addingTimeInterval(0.35))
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

    func testEveryPressThatSendsCounts() async {
        let client = FakeChatClient()
        let conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
        let composer = ChatComposerModel(conversation: conversation)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: Self.messages(1...4))))
        XCTAssertEqual(conversation.readerSignals(of: composer), .none)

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
        XCTAssertEqual(conversation.readerSignals(of: composer), ChatReaderSignals(ownSends: 7, edits: 0))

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

    /// The button's middle, when it is drawn: a filled capsule over the feed's bottom, in the middle.
    private func jumpButton(in hosted: Hosted) throws -> NSPoint? {
        let view = try XCTUnwrap(hosted.window.contentView)
        let image = try XCTUnwrap(view.bitmapImageRepForCachingDisplay(in: view.bounds))
        view.cacheDisplay(in: view.bounds, to: image)
        let scale = CGFloat(image.pixelsHigh) / view.bounds.height
        let width = Int(80 * scale), left = (image.pixelsWide - width) / 2
        var filled: [Int] = []
        for y in (image.pixelsHigh - Int(40 * scale))..<image.pixelsHigh {
            // The feed's own background is the window's: nothing is drawn there.
            for x in left..<(left + width) where (image.colorAt(x: x, y: y)?.alphaComponent ?? 0) > 0.9 { filled.append(y) }
        }
        // More than the letters of a line would fill.
        guard let top = filled.first, let bottom = filled.last, filled.count > width * 10 else { return nil }
        let fromTop = CGFloat(top + bottom) / 2 / scale
        return view.convert(NSPoint(x: view.bounds.midX, y: view.isFlipped ? fromTop : view.bounds.maxY - fromTop), to: nil)
    }

    func testJumpToLatestShowsAboveTheEndAndLeads() throws {
        for follow in [Follow.none, .anchored, .embedded] {
            let feed = try open(follow, messages: Self.messages(1...60))
            XCTAssertNil(try jumpButton(in: feed), "\(follow): at the end")
            scroll(feed, up: 600)
            feed.source.messages.append(Self.reply(61, lines: 4))
            settle()
            let button = try XCTUnwrap(try jumpButton(in: feed), "\(follow): above the end")
            // A window that is not on screen takes no press; this one shows nothing.
            feed.window.alphaValue = 0
            feed.window.orderFrontRegardless()
            for type in [NSEvent.EventType.leftMouseDown, .leftMouseUp] {
                feed.window.sendEvent(try XCTUnwrap(NSEvent.mouseEvent(
                    with: type, location: button, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                    windowNumber: feed.window.windowNumber, context: nil, eventNumber: 0, clickCount: 1, pressure: 1
                )))
                settle()
            }
            settle()
            settle()
            XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "\(follow)")
            assertInView("m61", in: feed)
            XCTAssertNil(try jumpButton(in: feed), "\(follow): back at the end")
        }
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
        XCTAssertEqual(conversation.readerSignals(of: composer).edits, 1)
        conversation.stop()
    }
}
#endif
