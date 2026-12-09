import ChatUI
import SwiftUI
import UIKit
import UniformTypeIdentifiers
import XCTest
@testable import WatchtowerMobile

/// The phone's text field takes a pasted image the iOS way (phone images spec §1): the edit menu's Paste is offered for
/// an image or text, an image goes to `onPasteImages` with no text inserted, a text paste stays text. A named
/// pasteboard keeps the tests off the general one (no paste prompt).
@MainActor
final class PastingTextViewTests: XCTestCase {
    private var pasteboard: UIPasteboard!

    override func setUp() {
        super.setUp()
        pasteboard = UIPasteboard.withUniqueName()
    }

    override func tearDown() {
        if let pasteboard { UIPasteboard.remove(withName: pasteboard.name) }
        pasteboard = nil
        super.tearDown()
    }

    private func textView() -> PastingUITextView {
        let view = PastingUITextView()
        view.pasteboard = pasteboard
        return view
    }

    private func png() throws -> Data {
        let image = UIGraphicsImageRenderer(size: CGSize(width: 4, height: 4)).image { context in
            UIColor.red.setFill()
            context.fill(CGRect(x: 0, y: 0, width: 4, height: 4))
        }
        return try XCTUnwrap(image.pngData())
    }

    func testImagePasteCallsOnPasteData() throws {
        let view = textView()
        view.text = "hi"
        var pasted: [[Data]] = []
        view.onPasteImages = { pasted.append($0) }
        let data = try png()
        pasteboard.setData(data, forPasteboardType: UTType.png.identifier)

        view.paste(nil)

        XCTAssertEqual(pasted.count, 1)
        XCTAssertEqual(pasted.first?.count, 1)
        XCTAssertEqual(pasted.first?.first?.prefix(4), Data([0x89, 0x50, 0x4E, 0x47]))
        XCTAssertEqual(view.text, "hi", "an image paste inserts no text")
    }

    func testTextPasteStaysText() {
        let view = textView()
        var called = false
        view.onPasteImages = { _ in called = true }
        pasteboard.string = "hello"

        view.paste(nil)

        XCTAssertEqual(view.text, "hello")
        XCTAssertFalse(called)
    }

    func testPasteOfferedForImageOrText() throws {
        let view = textView()
        view.onPasteImages = { _ in }
        let paste = #selector(UIResponder.paste(_:))
        XCTAssertFalse(view.canPerformAction(paste, withSender: nil), "an empty pasteboard offers no Paste")

        pasteboard.setData(try png(), forPasteboardType: UTType.png.identifier)
        XCTAssertTrue(view.canPerformAction(paste, withSender: nil))

        pasteboard.items = []
        pasteboard.string = "hello"
        XCTAssertTrue(view.canPerformAction(paste, withSender: nil))
    }

    func testAddMenuDisabledWithNoRoom() {
        XCTAssertTrue(ImageAddMenu(remaining: 0, allowsFiles: false) { _ in }.isDisabled)
        XCTAssertFalse(ImageAddMenu(remaining: 1, allowsFiles: false) { _ in }.isDisabled)
    }

    func testCursorChangeReportsTextAndCaret() {
        var text = ""
        var reports: [(String, Int)] = []
        let report: (String, Int) -> Void = { reports.append(($0, $1)) }
        let field = PastingTextField(text: Binding(get: { text }, set: { text = $0 }), placeholder: "Message", onCursorChange: report)
        let coordinator = field.makeCoordinator()
        let view = textView()
        view.delegate = coordinator

        view.insertText("hi @an")
        XCTAssertEqual(text, "hi @an")
        XCTAssertEqual(reports.last?.0, "hi @an")
        XCTAssertEqual(reports.last?.1, 6)

        view.selectedRange = NSRange(location: 2, length: 0)
        XCTAssertEqual(reports.last?.0, "hi @an")
        XCTAssertEqual(reports.last?.1, 2)
    }
}
