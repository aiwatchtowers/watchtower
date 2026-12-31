@testable import ChatUI
import ChatWire
import ImageIO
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

        let jpeg = try XCTUnwrap(UIImage(data: data)?.jpegData(compressionQuality: 0.8))
        pasteboard.items = [[UTType.jpeg.identifier: jpeg]]
        view.paste(nil)
        XCTAssertEqual(pasted.last, [jpeg], "a JPEG goes as stored, not re-encoded to PNG")
    }

    /// The Mac's rule (`PasteClassifier`): text beside an image wins, unless it is only a link (a browser's Copy Image).
    func testTextBesideAnImageWinsUnlessItIsALink() throws {
        let view = textView()
        var pasted: [[Data]] = []
        view.onPasteImages = { pasted.append($0) }
        let data = try png()

        pasteboard.items = [[UTType.utf8PlainText.identifier: "A sentence from a doc", UTType.png.identifier: data]]
        view.paste(nil)
        XCTAssertEqual(view.text, "A sentence from a doc")
        XCTAssertTrue(pasted.isEmpty)

        view.text = ""
        pasteboard.items = [[UTType.utf8PlainText.identifier: "https://example.com/a.png", UTType.png.identifier: data]]
        view.paste(nil)
        XCTAssertEqual(view.text, "")
        XCTAssertEqual(pasted, [[data]])
    }

    /// An image type the field does not keep as is (TIFF, BMP…) is decoded and sent as PNG: Paste never does nothing.
    func testTiffPastesAsPNG() throws {
        let view = textView()
        var pasted: [[Data]] = []
        view.onPasteImages = { pasted.append($0) }
        let image = try XCTUnwrap(UIImage(data: try png())?.cgImage)
        let tiff = NSMutableData()
        let destination = try XCTUnwrap(CGImageDestinationCreateWithData(tiff, UTType.tiff.identifier as CFString, 1, nil))
        CGImageDestinationAddImage(destination, image, nil)
        XCTAssertTrue(CGImageDestinationFinalize(destination))
        pasteboard.items = [[UTType.tiff.identifier: tiff as Data]]

        XCTAssertTrue(view.canPerformAction(#selector(UIResponder.paste(_:)), withSender: nil))
        view.paste(nil)

        XCTAssertEqual(pasted.first?.first?.prefix(4), Data([0x89, 0x50, 0x4E, 0x47]))
    }

    /// The pasted image reaches the chat's draft: the bytes the field hands over, named as `ChatComposerTextInput`
    /// names them, staged by the chat's paste hook.
    func testPastedImageReachesTheChatDraft() throws {
        let center = ChatsCenter(sender: ChatSender { _, _, _ in "" }) { _ in }
        let view = textView()
        view.onPasteImages = { images in
            for data in images {
                XCTAssertNil(ChatConversationView.stageImage(data, name: PastedImageName.for(data), center: center, conversation: 7))
            }
        }
        pasteboard.setData(try png(), forPasteboardType: UTType.png.identifier)

        view.paste(nil)

        XCTAssertEqual(center.drafts.draft(7).attachments.map(\.name), ["Pasted image.png"])
    }

    /// Four images at most per send: the fifth is refused with "Up to 4 images", the + has no room left.
    func testChatTakesFourImagesAtMost() throws {
        let center = ChatsCenter(sender: ChatSender { _, _, _ in "" }) { _ in }
        let data = try png()
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        for _ in 0..<4 {
            XCTAssertNil(ChatConversationView.stageImage(data, name: "Pasted image.png", center: center, conversation: 7))
        }
        XCTAssertEqual(ChatConversationView.imageRoom(center.drafts.draft(7).attachments), 0)
        XCTAssertEqual(ChatConversationView.stageImage(data, name: "Pasted image.png", center: center, conversation: 7),
                       "Up to 4 images")
        XCTAssertEqual(center.drafts.draft(7).attachments.filter(\.isImage).count, 4)
        XCTAssertNil(ChatConversationView.stageImage(Data("log".utf8), name: "build.log", center: center, conversation: 7),
                     "a file that is not an image is not counted")
    }

    /// "Up to 4 images" shows only after a refusal, and goes once an image is removed.
    func testCapNoticeOnlyAfterARefusalWhileFull() throws {
        let center = ChatsCenter(sender: ChatSender { _, _, _ in "" }) { _ in }
        let data = try png()
        for _ in 0..<4 { XCTAssertNil(center.attach(data: data, fileName: "Pasted image.png", conversation: 7)) }
        let full = center.drafts.draft(7).attachments
        XCTAssertNil(ChatConversationView.capNotice(refused: false, files: full), "the off + says it")
        XCTAssertEqual(ChatConversationView.capNotice(refused: true, files: full), "Up to 4 images")
        center.removeAttachment(full[0].id, conversation: 7)
        XCTAssertNil(ChatConversationView.capNotice(refused: true, files: center.drafts.draft(7).attachments))
    }

    /// A draft past the cap (a queued message's files restored beside new pills) is refused at send and kept.
    func testSendRefusesMoreThanFourImages() async throws {
        let center = ChatsCenter(sender: ChatSender { _, _, _ in "" }) { _ in }
        let data = try png()
        for _ in 0..<5 { XCTAssertNil(center.attach(data: data, fileName: "Pasted image.png", conversation: 7)) }
        center.client.setGate(ChatsGateModel(ChatFixture.inputs()))
        let turn = ChatTurnRequest(conversationID: 7, mode: .send, text: "hi", clientKey: "k", draft: ChatTurnDraft(text: "hi"))

        let echo = try await center.client.send(.turn(turn))

        guard case let .refused(_, message) = echo else { return XCTFail("\(echo) not refused") }
        XCTAssertEqual(message, "Up to 4 images")
        XCTAssertEqual(center.drafts.draft(7).attachments.count, 5, "the draft is kept")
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
        XCTAssertTrue(ImageAddMenu(remaining: 1, allowsFiles: false, loading: .constant(true)) { _ in }.isDisabled, "one load at a time")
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

    /// A text set from outside moves the owner's caret with it: the picker's mid-text completion leaves it after the
    /// name, a settled send that drops the sent prefix keeps it after what was typed since, a clear puts it at 0.
    func testOutsideEditMovesTheCaret() {
        let view = textView()
        view.text = "hi @an there"
        view.selectedRange = NSRange(location: 6, length: 0)
        XCTAssertEqual(PastingTextField.setText("hi @Anna  there", in: view), 9)
        XCTAssertEqual(view.selectedRange, NSRange(location: 9, length: 0))

        view.text = "Hello next"
        view.selectedRange = NSRange(location: 10, length: 0)
        XCTAssertEqual(PastingTextField.setText(" next", in: view), 5)

        view.selectedRange = NSRange(location: 2, length: 0)
        XCTAssertEqual(PastingTextField.setText("", in: view), 0, "a send clears it")

        view.text = "@Ann"
        view.selectedRange = NSRange(location: 4, length: 0)
        XCTAssertEqual(PastingTextField.setText("@Anna ", in: view), 6, "a name completed letter for letter")

        view.text = "@A"
        view.selectedRange = NSRange(location: 1, length: 0)
        XCTAssertEqual(PastingTextField.setText("@Anna A", in: view), 6, "the text after the caret starts like the name")

        view.text = "hi there"
        view.selectedRange = NSRange(location: 2, length: 0)
        XCTAssertEqual(PastingTextField.setText("hi all", in: view), 2, "an edit behind the caret")
    }

    func testFieldReadsItsPlaceholderToVoiceOver() {
        let view = textView()
        view.placeholder = "Message"
        XCTAssertEqual(view.accessibilityLabel, "Message")
    }

    // MARK: - Long text in the session's composer (#1508)

    /// The Workchat's composer in a window, under a feed, as `WorkchatView` places it.
    private func hostedComposer(_ draft: ComposerDraft) throws -> (window: UIWindow, view: PastingUITextView) {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView: HostedComposer(draft: draft))
        window.makeKeyAndVisible()
        settle(window)
        let view = try XCTUnwrap(Self.textView(in: window))
        return (window, view)
    }

    private static func textView(in view: UIView) -> PastingUITextView? {
        (view as? PastingUITextView) ?? view.subviews.lazy.compactMap(textView(in:)).first
    }

    private func settle(_ window: UIWindow) {
        for _ in 0..<3 {
            window.layoutIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        }
    }

    private func caretIsVisible(_ view: UITextView) throws -> Bool {
        let caret = view.caretRect(for: try XCTUnwrap(view.selectedTextRange).end)
        return caret.minY >= view.bounds.minY - 1 && caret.maxY <= view.bounds.maxY + 1
    }

    private func state(_ view: UITextView) -> String {
        "scrolls \(view.isScrollEnabled) bounds \(view.bounds) content \(view.contentSize) caret \(view.caretRect(for: view.endOfDocument))"
    }

    func testTypedLinesKeepTheCaretInView() throws {
        let draft = ComposerDraft()
        let (window, view) = try hostedComposer(draft)
        defer { window.isHidden = true }
        view.becomeFirstResponder()
        for line in 1...12 {
            view.insertText(line == 1 ? "line 1" : "\nline \(line)")
            settle(window)
            XCTAssertTrue(try caretIsVisible(view), "line \(line): \(state(view))")
        }
        XCTAssertTrue(view.isScrollEnabled, "twelve lines scroll")
    }

    func testWrappedTextKeepsTheCaretInView() throws {
        let draft = ComposerDraft()
        let (window, view) = try hostedComposer(draft)
        defer { window.isHidden = true }
        view.becomeFirstResponder()
        for word in 1...70 {
            view.insertText("word\(word) ")
            if word.isMultiple(of: 5) {
                settle(window)
                XCTAssertTrue(try caretIsVisible(view), "word \(word): \(state(view))")
            }
        }
        XCTAssertTrue(view.isScrollEnabled, "a long paragraph scrolls")
    }

    func testDraftPutBackShowsItsEnd() throws {
        let draft = ComposerDraft()
        let (window, view) = try hostedComposer(draft)
        defer { window.isHidden = true }
        view.becomeFirstResponder()
        draft.text = (1...12).map { "line \($0)" }.joined(separator: "\n")
        settle(window)
        XCTAssertTrue(view.isScrollEnabled, state(view))
        XCTAssertTrue(try caretIsVisible(view), state(view))
    }

    func testDictatedTextKeepsTheCaretInView() throws {
        let draft = ComposerDraft()
        let (window, view) = try hostedComposer(draft)
        defer { window.isHidden = true }
        view.becomeFirstResponder()
        var said = ""
        for word in 1...70 {
            said += "word\(word) "
            view.setMarkedText(said, selectedRange: NSRange(location: said.utf16.count, length: 0))
            if word.isMultiple(of: 5) {
                settle(window)
                XCTAssertTrue(try caretIsVisible(view), "word \(word): \(state(view))")
            }
        }
        view.unmarkText()
        settle(window)
        XCTAssertTrue(view.isScrollEnabled)
        XCTAssertTrue(try caretIsVisible(view), state(view))
    }

    func testTheOwnersScrollStaysThroughALayout() throws {
        let draft = ComposerDraft()
        let (window, view) = try hostedComposer(draft)
        defer { window.isHidden = true }
        view.becomeFirstResponder()
        draft.text = (1...12).map { "line \($0)" }.joined(separator: "\n")
        settle(window)
        XCTAssertGreaterThan(view.contentOffset.y, 0)
        view.setContentOffset(.zero, animated: false)
        view.setNeedsLayout()
        settle(window)
        XCTAssertEqual(view.contentOffset.y, 0, "a layout does not pull the reader back to the caret")
        draft.text = ""
        settle(window)
        XCTAssertFalse(view.isScrollEnabled, "a sent text leaves one line")
        XCTAssertEqual(view.contentOffset.y, 0)
    }

    /// SwiftUI measures a view at more widths than it gives it: a wide probe must not turn the scrolling off.
    func testAWideProbeLeavesALongTextScrolling() {
        let view = textView()
        view.frame = CGRect(x: 0, y: 0, width: 200, height: 100)
        view.text = String(repeating: "word ", count: 80)
        view.layoutIfNeeded()
        XCTAssertTrue(view.isScrollEnabled)
        _ = PastingTextField.fittingSize(ProposedViewSize(width: 100_000, height: nil), view: view, lines: 1...5, minHeight: 0)
        view.layoutIfNeeded()
        XCTAssertTrue(view.isScrollEnabled, "the view is still 200 pt wide")
    }

    func testAnEditAboveTheFoldShowsItsLine() throws {
        let draft = ComposerDraft()
        let (window, view) = try hostedComposer(draft)
        defer { window.isHidden = true }
        view.becomeFirstResponder()
        draft.text = (1...12).map { "line \($0)" }.joined(separator: "\n")
        settle(window)
        let end = view.contentOffset.y
        view.selectedRange = NSRange(location: 8, length: 0)
        view.setContentOffset(CGPoint(x: 0, y: end), animated: false)
        view.insertText("x")
        settle(window)
        XCTAssertTrue(try caretIsVisible(view), state(view))
        XCTAssertLessThan(view.contentOffset.y, end)
    }

    func testAShorterViewKeepsTheCaretInView() throws {
        let view = textView()
        view.frame = CGRect(x: 0, y: 0, width: 200, height: 200)
        view.text = (1...7).map { "line \($0)" }.joined(separator: "\n")
        view.selectedRange = NSRange(location: view.text.utf16.count, length: 0)
        view.layoutIfNeeded()
        view.frame.size.height = 60
        view.layoutIfNeeded()
        XCTAssertTrue(view.isScrollEnabled)
        XCTAssertTrue(try caretIsVisible(view), state(view))
    }

    func testFiveLinesFitWhole() throws {
        let view = textView()
        view.text = "1\n2\n3\n4\n5"
        let size = try XCTUnwrap(PastingTextField.fittingSize(ProposedViewSize(width: 300, height: nil), view: view,
                                                              lines: 1...5, minHeight: 0))
        XCTAssertGreaterThanOrEqual(size.height, view.sizeThatFits(CGSize(width: 300, height: 10_000)).height)
    }
}

@Observable
private final class ComposerDraft {
    var text = ""
}

private struct HostedComposer: View {
    @Bindable var draft: ComposerDraft

    var body: some View {
        ScrollView { Color.clear.frame(height: 900) }
            .safeAreaInset(edge: .bottom, spacing: 0) {
                WorkchatComposerBar(text: $draft.text, mode: .message) {}
            }
    }
}
