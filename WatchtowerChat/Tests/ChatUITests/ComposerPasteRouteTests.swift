import XCTest
@testable import ChatUI
import WatchtowerChatText

/// Where a paste goes (#2065 §6, #2833 §4.2): an image is a token in the Workchat and a chip elsewhere; one long link
/// is a link chip; a long text is the Workchat's token, else a field chip; anything else is plain text.
final class ComposerPasteRouteTests: XCTestCase {
    private let long = String(repeating: "line\n", count: PasteClassifier.longTextLines)
    private let short = String(repeating: "a", count: 20)

    /// An `https://example.com/…` address exactly `length` characters long.
    private func url(length: Int) -> String {
        let base = "https://example.com/"
        return base + String(repeating: "a", count: length - base.count)
    }

    func testImagesAreTokensInTheWorkchatAndChipsElsewhere() {
        XCTAssertEqual(ComposerPasteRoute.route(isImage: true, text: nil, inlinePastes: true), .token)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: true, text: nil, inlinePastes: false), .chip)
    }

    func testLongTextIsTheWorkchatsTokenOrAFieldChip() {
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: long, inlinePastes: true), .token)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: long, inlinePastes: false), .fieldChip)
        let wide = String(repeating: "a", count: PasteClassifier.longTextCharacters)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: wide, inlinePastes: false), .fieldChip)
    }

    func testLinkLongerThanFortyCharactersIsALinkChip() {
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: url(length: 41), inlinePastes: false), .linkChip)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: url(length: 41), inlinePastes: true), .linkChip)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: " \(url(length: 60))\n", inlinePastes: false),
                       .linkChip, "surrounding whitespace is trimmed")
    }

    func testFortyCharacterLinkIsPlain() {
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: url(length: 40), inlinePastes: false), .plain)
    }

    func testNonWebLinkIsPlain() {
        let ftp = "ftp://example.com/" + String(repeating: "a", count: 40)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: ftp, inlinePastes: false), .plain)
    }

    func testShortTextIsPlain() {
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: short, inlinePastes: false), .plain)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: short, inlinePastes: true), .plain)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: nil, inlinePastes: false), .plain)
    }

    func testUrlInsideTextIsPlain() {
        let text = "see https://example.com/" + String(repeating: "a", count: 40) + " please"
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: text, inlinePastes: false), .plain)
    }

    /// A text drop calls the same `paste(text:)` as ⌘V, so it routes the same way (D10).
    func testTextDropRoutesLikePaste() {
        let log = (1...20).map { "log line \($0)" }.joined(separator: "\n")
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: log, inlinePastes: false), .fieldChip)
        var state = ComposerFieldState(bound: "")
        guard case .chip = state.paste(text: log, inlinePastes: false) else { return XCTFail("a dropped log is a chip") }
    }

    func testInlinePastesDefaultsOff() {
        XCTAssertFalse(ChatComposerFieldConfig(placeholder: "Ask").inlinePastes)
    }
}
