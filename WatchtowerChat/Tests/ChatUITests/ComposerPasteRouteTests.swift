import XCTest
@testable import ChatUI
import WatchtowerChatText

/// Where a ⌘V goes (#2065 §6): with `inlinePastes` (the Workchat) an image and a long text become inline tokens;
/// without it (the AI chat) an image is a chip and a long text gets the "Attach as file" offer, as before.
final class ComposerPasteRouteTests: XCTestCase {
    private let long = String(repeating: "line\n", count: PasteClassifier.longTextLines)
    private let short = String(repeating: "a", count: 20)

    func testWorkchatRoutesImagesAndLongTextToTokens() {
        XCTAssertEqual(ComposerPasteRoute.route(isImage: true, text: "", inlinePastes: true), .token)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: long, inlinePastes: true), .token)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: short, inlinePastes: true), .plain)
    }

    func testAIChatKeepsChipAndOffer() {
        XCTAssertEqual(ComposerPasteRoute.route(isImage: true, text: "", inlinePastes: false), .chip)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: long, inlinePastes: false), .offerAsFile)
        XCTAssertEqual(ComposerPasteRoute.route(isImage: false, text: short, inlinePastes: false), .plain)
    }

    func testInlinePastesDefaultsOff() {
        XCTAssertFalse(ChatComposerFieldConfig(placeholder: "Ask").inlinePastes)
    }
}
