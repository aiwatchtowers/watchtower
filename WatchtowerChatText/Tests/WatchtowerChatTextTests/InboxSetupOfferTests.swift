import Foundation
import Testing
@testable import WatchtowerChatText

/// Where an answer's Set Up Inbox button stands (spec
/// 2026-12-31-chat-inbox-setup-button).
@Suite("InboxSetupOffer")
struct InboxSetupOfferTests {
    private static let raw = "watchtower-nav://inbox-setup?words=finance"
    private let link = NavLink.url("inbox-setup?words=finance")

    @Test(arguments: ["[Open it](\(raw))", "**[Open it](\(raw))**", "## [Open it](\(raw))"])
    func testALinkOnItsOwnLineIsTheButton(_ line: String) throws {
        let offer = try #require(InboxSetupOffer(answer: "Before.\n\n\(line)\n\nAfter."))
        #expect(offer.before == [.paragraph([.text("Before.")])])
        #expect(offer.url == link)
        #expect(offer.after == [.paragraph([.text("After.")])])
    }

    @Test(arguments: [
        "Press [here](\(raw)) now.", "- one\n- [here](\(raw))", "> see [here](\(raw))", "| a |\n|---|\n| [here](\(raw)) |"
    ])
    func testALinkInsideABlockPutsTheButtonUnderIt(_ text: String) throws {
        let offer = try #require(InboxSetupOffer(answer: text + "\n\nAfter."))
        #expect(offer.before + offer.after == MarkdownDocument.parse(text + "\n\nAfter."), "no text is lost")
        #expect(offer.after.count == 1)
        #expect(offer.url == link)
    }

    @Test func testOneAnswerHasOneButtonForItsLastLink() throws {
        let offer = try #require(InboxSetupOffer(
            answer: "Press [here](watchtower-nav://inbox-setup?words=other).\n\n[Set Up Inbox](\(Self.raw))"))
        #expect(offer.url == link)
        #expect(offer.before.count == 1)
        #expect(offer.after.isEmpty)
    }

    /// The first link's label must not vanish with the line.
    @Test func testTwoLinksOnOneLineStayAsText() throws {
        let line = "[Mail](watchtower-nav://inbox-setup?words=other) [Finance](\(Self.raw))"
        let offer = try #require(InboxSetupOffer(answer: line))
        #expect(offer.url == link)
        #expect(offer.before == MarkdownDocument.parse(line))
    }

    /// `URL(string:)` alone would show the owner "%20" in the words.
    @Test(arguments: [
        ("важны%20письма", "важны письма"), ("only%20\"urgent\"%20mail", "only \"urgent\" mail"),
        ("100%%20of%20mail", "100% of mail"), ("less%20of%20#release", "less of #release")
    ])
    func testWhatTheModelLeftUnencoded(_ query: String, _ words: String) throws {
        let offer = try #require(InboxSetupOffer(answer: "[a](watchtower-nav://inbox-setup?words=\(query))"))
        #expect(NavLink.inboxSetupWords(from: offer.url) == words)
    }

    @Test(arguments: [
        "No link.", "`[a](\(raw))`", "```\n[a](\(raw))\n```", "[a](\(raw)&save=1)", "[a](watchtower-nav://inbox)", "about inbox-setup"
    ])
    func testAnAnswerWithoutTheLinkHasNoButton(_ text: String) {
        #expect(InboxSetupOffer(answer: text) == nil, "\(text)")
    }
}
