import Foundation
import Testing
@testable import WatchtowerChatText

/// The link behind a chat's Set Up Inbox button (spec
/// 2026-12-31-chat-inbox-setup-button). The model writes it, so its words are
/// cleaned and anything unexpected is refused.
@Suite("InboxSetupLink")
struct InboxSetupLinkTests {
    private func words(_ raw: String) -> String? {
        URL(string: raw).flatMap(NavLink.inboxSetupWords(from:))
    }

    private func words(of text: String) throws -> String? {
        let encoded = try #require(text.addingPercentEncoding(withAllowedCharacters: .alphanumerics))
        return words("watchtower-nav://inbox-setup?words=\(encoded)")
    }

    @Test func testInboxSetupWords() throws {
        #expect(words("watchtower-nav://inbox-setup?words=Mail%20from%20finance%20%26%20legal") == "Mail from finance & legal")
        #expect(try words(of: "First line\r\nsecond\nthird\tfourth\u{2028}fifth") == "First line second third fourth fifth")
        #expect(try words(of: "a\u{0}b\u{202E}c\u{2066}d\u{200B}e\u{FEFF}f\u{E0041}g\u{7F}h\u{AD}i") == "abcdefghi")
        #expect(try words(of: "1+1 C++") == "1+1 C++")
        #expect(try words(of: "  padded \n") == "padded")
    }

    @Test func testWordsKeepOtherScriptsAndEmoji() throws {
        #expect(try words(of: "важны письма") == "важны письма")
        #expect(try words(of: "👩‍💻 ❤️") == "👩‍💻 ❤️")
    }

    @Test func testWordsAreCutAtTheLimit() throws {
        #expect(try words(of: String(repeating: "a", count: 1000))?.count == 1000)
        #expect(try words(of: String(repeating: "a", count: 1001)) == String(repeating: "a", count: 1000))
        // One visible letter under 3,000 marks is not one character of the limit.
        let stacked = try #require(try words(of: "ok " + "a" + String(repeating: "\u{301}", count: 3000)))
        #expect(stacked == "ok")
        let family = String(repeating: "👩‍💻", count: 400)
        let cut = try #require(try words(of: family))
        #expect(cut.unicodeScalars.count <= 1000)
        #expect(cut.allSatisfy { $0 == "👩‍💻" }, "cut between whole characters")
    }

    @Test func testNoWords() {
        #expect(words("watchtower-nav://inbox-setup")?.isEmpty == true)
        #expect(words("watchtower-nav://inbox-setup?words=")?.isEmpty == true)
        #expect(words("watchtower-nav://inbox-setup?words=%00%E2%80%AE")?.isEmpty == true)
    }

    @Test(arguments: [
        "watchtower-nav://inbox-setup?words=a&save=1", "watchtower-nav://inbox-setup?save=1",
        "watchtower-nav://inbox-setup?words=a&words=b", "watchtower-nav://inbox-setup?Words=a",
        "watchtower-nav://inbox-setup/now?words=a", "watchtower-nav://inbox-setup/?words=a",
        "watchtower-nav://inbox-setup?words=a#now", "watchtower-nav://me@inbox-setup?words=a",
        "watchtower-nav://me:pw@inbox-setup?words=a", "watchtower-nav://inbox-setup:80?words=a",
        "watchtower-nav://inbox-setup?words=%FF"
    ])
    func testOtherParametersAreRejected(_ raw: String) {
        #expect(words(raw) == nil, "\(raw)")
    }

    @Test(arguments: [
        "watchtower-nav://inbox?words=a", "watchtower-nav://targets?words=a", "https://inbox-setup?words=a",
        "watchtower-nav:inbox-setup?words=a"
    ])
    func testWordsOnAnotherScreenAreRejected(_ raw: String) {
        #expect(words(raw) == nil, "\(raw)")
    }

    // MARK: - The button's place in an answer

    private static let raw = "watchtower-nav://inbox-setup?words=finance"
    private let link = URL(string: raw)!

    @Test func testALinkOnItsOwnLineIsAButton() {
        for line in ["[Open it](\(Self.raw))", "**[Open it](\(Self.raw))**", "## [Open it](\(Self.raw))"] {
            let pieces = InboxSetupOffer.pieces(in: "Before.\n\n\(line)\n\nAfter.")
            #expect(pieces == [
                .blocks([.paragraph([.text("Before.")])]), .button(link), .blocks([.paragraph([.text("After.")])])
            ], "\(line)")
        }
    }

    @Test(arguments: [
        "Press [here](\(raw)) now.", "- one\n- [here](\(raw))", "> see [here](\(raw))", "| a |\n|---|\n| [here](\(raw)) |"
    ])
    func testALinkInsideABlockPutsTheButtonUnderIt(_ text: String) throws {
        let pieces = try #require(InboxSetupOffer.pieces(in: text))
        #expect(pieces == [.blocks(MarkdownDocument.parse(text)), .button(link)])
    }

    @Test func testLettersTheModelLeftUnencoded() throws {
        let pieces = try #require(InboxSetupOffer.pieces(in: "[a](watchtower-nav://inbox-setup?words=важны%20письма)"))
        guard case let .button(url) = pieces.first else { return #expect(Bool(false), "no button") }
        #expect(NavLink.inboxSetupWords(from: url) == "важны письма")
    }

    @Test func testTheSameLinkTwiceIsOneButton() {
        let pieces = InboxSetupOffer.pieces(in: "Press [here](\(Self.raw)).\n\n[Set Up Inbox](\(Self.raw))")
        #expect(pieces?.filter { $0 == .button(link) }.count == 1)
        #expect(pieces?.last == .button(link))
    }

    @Test(arguments: [
        "No link.", "`[a](\(raw))`", "```\n[a](\(raw))\n```", "[a](\(raw)&save=1)", "[a](watchtower-nav://inbox)", "about inbox-setup"
    ])
    func testAnAnswerWithoutTheLinkHasNoButton(_ text: String) {
        #expect(InboxSetupOffer.pieces(in: text) == nil, "\(text)")
    }
}
