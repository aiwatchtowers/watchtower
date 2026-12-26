import AppKit
import ChatUI
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import XCTest

/// The mic at real fields in real windows, which are never ordered in: a
/// child panel of such a window is attached to it and stays off screen too.
/// The next main-loop turn is a queue the test runs, and the displays are
/// made up: a CI runner may have none.
@MainActor
final class DictationMicPanelTests: XCTestCase {
    private var turns: [@MainActor () -> Void] = []
    private var sends = 0
    private var accepts = true
    private var preference: Int?
    private var settingsOpen = true
    private var settingsOpened = 0
    private var popovers: [FakePopover] = []
    private var listens = false
    private var stops = 0
    private var controller: DictationMicController?
    private var presenter: DictationMicPresenter?
    private var windows: [NSWindow] = []
    private var defaults = UserDefaults.standard
    private var suite = ""
    private var displays = DictationMicDisplays(all: [], haveSeparateSpaces: true)

    /// SwiftUI and AppKit only log a warning when a view is put where they do not support it.
    override func record(_ issue: XCTIssue) {
        guard issue.compactDescription.contains("is not supported and may result in a broken view hierarchy") else {
            return super.record(issue)
        }
        super.record(XCTIssue(type: .assertionFailure, compactDescription: issue.compactDescription))
    }

    override func setUp() async throws {
        try await super.setUp()
        suite = "DictationMicPanelTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        let dictation = MacDictation(
            isAvailable: { true },
            send: { [weak self] in
                self?.sends += 1
                return self?.accepts ?? false
            },
            preference: { [weak self] in self?.preference },
            openSettings: { [weak self] in
                self?.settingsOpened += 1
                return self?.settingsOpen ?? false
            },
            isListening: { [weak self] in self?.listens ?? false },
            stop: { [weak self] in
                self?.stops += 1
                self?.listens = false
            }
        )
        let schedule: (@escaping @MainActor () -> Void) -> Void = { [weak self] in self?.turns.append($0) }
        let controller = DictationMicController(dictation: dictation, defaults: defaults, schedule: schedule)
        displays = .init(all: [Self.display(x: 0)], haveSeparateSpaces: true)
        let presenter = DictationMicPresenter(
            controller: controller, displays: { [weak self] in self?.displays ?? .init(all: [], haveSeparateSpaces: true) },
            makePopover: { [weak self] in
                let popover = FakePopover()
                self?.popovers.append(popover)
                return popover
            },
            schedule: schedule
        )
        presenter.start()
        self.controller = controller
        self.presenter = presenter
    }

    override func tearDown() async throws {
        controller?.stop()
        controller = nil
        presenter = nil
        turns = []
        popovers = []
        windows.forEach { $0.close() }
        windows = []
        defaults.removePersistentDomain(forName: suite)
        try await super.tearDown()
    }

    // MARK: - The panel

    func testThePanelNeverBecomesKeyOrMain() throws {
        let (window, _) = try focusedField()
        let panel = try panel()
        XCTAssertFalse(panel.canBecomeKey)
        XCTAssertFalse(panel.canBecomeMain)
        XCTAssertTrue(panel.styleMask.contains(.nonactivatingPanel))
        XCTAssertTrue(panel.parent === window)
        XCTAssertFalse(panel.isVisible, "attached to a window that is not on screen, it is not either")
    }

    func testAClickKeepsTheKeyboardInTheField() throws {
        let (window, _) = try focusedField()
        let editor = try XCTUnwrap(window.firstResponder as? NSTextView)
        try click(mic())
        XCTAssertTrue(window.firstResponder === editor)
        XCTAssertEqual(sends, 1)
    }

    func testOneStartPerClick() throws {
        _ = try focusedField()
        try click(mic())
        try click(mic())
        XCTAssertEqual(sends, 2)
    }

    /// A start over a running dictation would end it some seconds later (#3571).
    func testAClickWhileMacOSListensStopsItAndTheNextOneStarts() throws {
        let (window, _) = try focusedField()
        let editor = window.firstResponder
        try click(mic())
        listens = true
        try click(mic())
        XCTAssertEqual([sends, stops], [1, 1])
        XCTAssertTrue(popovers.isEmpty, "dictation worked, so nothing offers to turn it on")
        XCTAssertTrue(window.firstResponder === editor)
        try click(mic())
        XCTAssertEqual([sends, stops], [2, 1])
        XCTAssertTrue(popovers.isEmpty, "the count of clicks starts anew after a stop")
    }

    func testTheSecondHalfOfADoubleClickDoesNothing() throws {
        func click(_ count: Int) throws -> NSEvent {
            try XCTUnwrap(NSEvent.mouseEvent(with: .leftMouseUp, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: 0,
                                             context: nil, eventNumber: 0, clickCount: count, pressure: 0))
        }
        XCTAssertFalse(DictationMicView.isSecondOfDoubleClick(nil), "VoiceOver presses it without an event")
        XCTAssertFalse(DictationMicView.isSecondOfDoubleClick(try click(1)))
        XCTAssertTrue(DictationMicView.isSecondOfDoubleClick(try click(2)))
    }

    func testOnePanelIsReusedBetweenFields() throws {
        let first = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let second = NSTextField(frame: NSRect(x: 20, y: 60, width: 200, height: 22))
        let window = makeWindow([first, second])
        focus(first, in: window)
        let panel = try panel()
        XCTAssertEqual(panel.frame, corner(of: first))
        focus(second, in: window)
        XCTAssertTrue(try self.panel() === panel)
        XCTAssertEqual(panel.frame, corner(of: second))

        let third = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let other = makeWindow([third])
        resignKey(window)
        focus(third, in: other)
        XCTAssertTrue(try self.panel() === panel, "also in another window")
        XCTAssertTrue(panel.parent === other)
        XCTAssertEqual(window.childWindows ?? [], [])
    }

    /// Under a web editor the mic has its strip and nothing else: beside it is code.
    func testTheMicStandsOnlyInAWebEditorsStrip() throws {
        let webView = DictationWebView(frame: NSRect(x: 20, y: 60, width: 200, height: 100))
        let strip = NSView(frame: NSRect(x: 20, y: 30, width: 200, height: 30))
        let window = makeWindow([webView, strip])
        webView.strip = strip
        webView.hasEditableFocus = true
        focus(webView, in: window)
        let panel = try panel()
        let onScreen = window.convertToScreen(strip.convert(strip.bounds, to: nil))
        XCTAssertEqual(panel.frame, CGRect(x: onScreen.maxX - 32, y: onScreen.minY + 2, width: 26, height: 26))
        strip.setFrameOrigin(NSPoint(x: 20, y: 34))
        runTurns()
        XCTAssertEqual(panel.frame.minY, onScreen.minY + 6, "the strip moved, not the web view")
        strip.setFrameSize(NSSize(width: 60, height: 30))
        runTurns()
        XCTAssertEqual(panel.frame.maxX, onScreen.minX + 54, "a narrow strip too")
        strip.setFrameSize(NSSize(width: 60, height: 10))
        runTurns()
        XCTAssertNil(panel.parent, "no room in the strip hides it")
    }

    func testItFollowsTheFieldAndTheWindow() throws {
        let field = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let box = NSView(frame: NSRect(x: 0, y: 0, width: 260, height: 60))
        box.autoresizingMask = [.minXMargin]
        box.addSubview(field)
        let window = makeWindow([box])
        focus(field, in: window)
        let panel = try panel()
        func assertFollowed(_ change: String, _ apply: () -> Void) {
            let before = panel.frame
            apply()
            runTurns()
            XCTAssertNotEqual(panel.frame, before, change)
            XCTAssertEqual(panel.frame, corner(of: field), change)
        }
        assertFollowed("the field moved") { field.setFrameOrigin(NSPoint(x: 10, y: 30)) }
        assertFollowed("the field grew") { field.setFrameSize(NSSize(width: 240, height: 22)) }
        assertFollowed("an ancestor moved") { box.setFrameOrigin(NSPoint(x: 15, y: 40)) }
        assertFollowed("the window was resized") { window.setContentSize(NSSize(width: 500, height: 200)) }
        assertFollowed("the window moved") { window.setFrameOrigin(NSPoint(x: 300, y: 300)) }
    }

    func testAWindowPartlyOffTheScreenKeepsTheMicOnIt() throws {
        let field = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let window = makeWindow([field])
        focus(field, in: window)
        let screen = displays.all[0].usable
        window.setFrameOrigin(NSPoint(x: screen.maxX - 150, y: screen.midY))
        runTurns()
        let mic = try panel().frame
        XCTAssertTrue(screen.contains(mic))
        XCTAssertEqual(mic.maxX, screen.maxX - DictationMicMetrics.inset)
        window.setFrameOrigin(NSPoint(x: screen.maxX - 10, y: screen.midY))
        runTurns()
        XCTAssertNil(presenter?.host, "the field is off the screen")
    }

    /// More of the window is on the right display, more of its field on the left one.
    func testAWindowAcrossTwoDisplaysHasTheMicWhereItIsDrawn() throws {
        let field = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let window = makeWindow([field])
        displays.all.append(Self.display(x: 1440))
        window.setFrameOrigin(NSPoint(x: 1440 - 150, y: 300))
        focus(field, in: window)
        XCTAssertEqual(try panel().frame, corner(of: field))
        XCTAssertGreaterThanOrEqual(try panel().frame.minX, 1440)
        displays.haveSeparateSpaces = false
        NotificationCenter.default.post(name: NSApplication.didChangeScreenParametersNotification, object: NSApp)
        runTurns()
        XCTAssertEqual(try panel().frame.maxX, 1440 - DictationMicMetrics.inset, "drawn on both: where most of the field is")
    }

    /// The Dock grows over the field's right end.
    func testAChangeOfTheDisplaysMovesTheMic() throws {
        let (window, field) = try focusedField()
        let right = window.convertToScreen(field.convert(field.bounds, to: nil)).maxX - 60
        displays.all[0].usable.size.width = right
        NotificationCenter.default.post(name: NSApplication.didChangeScreenParametersNotification, object: NSApp)
        runTurns()
        XCTAssertEqual(try panel().frame.maxX, right - DictationMicMetrics.inset)
    }

    /// Only a full-screen window, and a sheet or a popover over one, covers
    /// the part the Dock takes, where this field is.
    func testInFullScreenTheWholeDisplayCounts() throws {
        displays.all[0].usable = CGRect(x: 0, y: 500, width: 1440, height: 370)
        for over in ["the window", "a sheet", "a popover", "a popover of a sheet"] {
            let field = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
            let main = try XCTUnwrap(makeWindow(over == "the window" ? [field] : [], type: SpaceWindow.self) as? SpaceWindow)
            var window: NSWindow = main
            if over.contains("sheet") {
                let sheet = try XCTUnwrap(makeWindow(over == "a sheet" ? [field] : [], type: SpaceWindow.self) as? SpaceWindow)
                sheet.over = main
                window = sheet
            }
            if over.contains("a popover") {
                let popoverWindow = try XCTUnwrap(NSClassFromString("_NSPopoverWindow") as? NSWindow.Type)
                let popover = makeWindow([field], type: popoverWindow)
                window.addChildWindow(popover, ordered: .above)
                window = popover
            }
            focus(field, in: window)
            XCTAssertNil(presenter?.host, over)
            main.isFullScreen = true
            NotificationCenter.default.post(name: NSWindow.didEnterFullScreenNotification, object: main)
            runTurns()
            XCTAssertNotNil(presenter?.host, over)
            main.isFullScreen = false
            NotificationCenter.default.post(name: NSWindow.didExitFullScreenNotification, object: main)
            runTurns()
            XCTAssertNil(presenter?.host, over)
            resignKey(window)
            runTurns()
        }
    }

    /// "Always show scroll bars": the scroller takes its own part of the field.
    func testTheMicIsBesideAVisibleScroller() throws {
        let scroll = NSTextView.scrollableTextView()
        scroll.frame = NSRect(x: 20, y: 20, width: 200, height: 60)
        scroll.scrollerStyle = .legacy
        scroll.autohidesScrollers = false
        let window = makeWindow([scroll])
        focus(try XCTUnwrap(scroll.documentView), in: window)
        let scroller = try XCTUnwrap(scroll.verticalScroller)
        XCTAssertFalse(scroller.isHidden)
        let bar = window.convertToScreen(scroller.convert(scroller.bounds, to: nil))
        XCTAssertGreaterThan(bar.width, 5)
        XCTAssertEqual(try panel().frame.maxX, bar.minX - DictationMicMetrics.inset)
    }

    func testItHidesWhenTheFieldScrollsOut() throws {
        let field = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let document = FlippedView(frame: NSRect(x: 0, y: 0, width: 300, height: 900))
        document.addSubview(field)
        let scroll = NSScrollView(frame: NSRect(x: 0, y: 0, width: 320, height: 160))
        scroll.documentView = document
        let window = makeWindow([scroll])
        focus(field, in: window)
        let panel = try panel()
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 200))
        runTurns()
        XCTAssertNil(presenter?.host)
        XCTAssertNil(panel.parent)
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 10))
        runTurns()
        XCTAssertTrue(try self.panel() === panel)
        XCTAssertEqual(panel.frame, corner(of: field))
    }

    func testItHidesWhenTheWindowCloses() throws {
        let (window, _) = try focusedField()
        let panel = try panel()
        window.close()
        XCTAssertNil(presenter?.host)
        XCTAssertNil(panel.parent)
        XCTAssertFalse(panel.isVisible)
    }

    func testAClosedWindowAndADroppedPresenterAreReleased() throws {
        weak var closed: NSWindow?
        try autoreleasepool {
            let text = NSTextView.scrollableTextView()
            text.frame = NSRect(x: 20, y: 20, width: 200, height: 60)
            let window = makeWindow([text])
            closed = window
            focus(try XCTUnwrap(text.documentView), in: window)
            XCTAssertNotNil(presenter?.host)
            window.close()
            windows = []
        }
        XCTAssertNil(closed)

        let (window, field) = try focusedField()
        weak let dropped = presenter
        autoreleasepool { presenter = nil }
        XCTAssertNil(dropped)
        XCTAssertEqual(window.childWindows ?? [], [], "its panel goes with it")
        field.setFrameOrigin(NSPoint(x: 30, y: 30))
        XCTAssertTrue(turns.isEmpty, "nothing is observed any more")
    }

    /// Once the focus is gone, no ancestor of the old field is observed.
    func testAFieldThatLostTheFocusIsNotFollowed() throws {
        let (window, field) = try focusedField()
        window.makeFirstResponder(nil)
        runTurns()
        XCTAssertNil(presenter?.host)
        field.setFrameOrigin(NSPoint(x: 30, y: 30))
        window.contentView?.setFrameSize(NSSize(width: 330, height: 170))
        window.setFrameOrigin(NSPoint(x: 310, y: 310))
        XCTAssertTrue(turns.isEmpty)
    }

    // MARK: - Popovers

    /// A click outside a transient popover closes it, and a panel would be
    /// outside. A popover cannot show over a window that is not on screen, so
    /// this is the window class a popover uses, by its private name, which
    /// the presenter's rule depends on.
    func testInAPopoverItIsASubview() throws {
        let popoverWindow = try XCTUnwrap(NSClassFromString("_NSPopoverWindow") as? NSWindow.Type)
        let field = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let window = makeWindow([field], type: popoverWindow)
        focus(field, in: window)
        guard case .subview(let view) = try XCTUnwrap(presenter?.host) else { return XCTFail("a panel in a popover") }
        try assertAboveContent(view, in: window)
        XCTAssertEqual(window.convertToScreen(view.convert(view.bounds, to: nil)), corner(of: field))
        XCTAssertEqual(window.childWindows ?? [], [])

        let editor = try XCTUnwrap(window.firstResponder as? NSTextView)
        try click(mic())
        XCTAssertTrue(window.firstResponder === editor, "in the field's own window a click could take the keyboard")
        XCTAssertEqual(sends, 1)

        window.makeFirstResponder(nil)
        runTurns()
        XCTAssertNil(view.superview)
        XCTAssertNil(presenter?.host)
    }

    /// SwiftUI's popovers hold a hosting view, which does its own hit
    /// testing. In a comment field the mic also stands over the strip that
    /// takes clicks for the text.
    func testInAHostedPopoverAClickReachesTheMic() throws {
        let popoverWindow = try XCTUnwrap(NSClassFromString("_NSPopoverWindow") as? NSWindow.Type)
        let roots = [
            AnyView(TextField("Name", text: .constant("")).textFieldStyle(.roundedBorder)),
            AnyView(CommentTextEditor(text: .constant("note")))
        ]
        for (index, root) in roots.enumerated() {
            let hosted = NSHostingView(rootView: root.padding().frame(width: 300, height: 120))
            let window = makeWindow([], type: popoverWindow)
            window.contentView = hosted
            settle(hosted)
            let field: NSView = try index == 0
                ? XCTUnwrap(Self.first(NSTextField.self, in: hosted)) : XCTUnwrap(Self.first(NSTextView.self, in: hosted))
            focus(field, in: window)
            let editor = try XCTUnwrap(window.firstResponder as? NSTextView)
            settle(hosted)
            try assertAboveContent(mic(), in: window)
            try click(mic())
            XCTAssertEqual(sends, index + 1)
            XCTAssertTrue(window.firstResponder === editor)
            resignKey(window)
            runTurns()
        }
    }

    // MARK: - Text

    func testLongTextInATextFieldIsNeverUnderTheMic() throws {
        let (window, field) = try focusedField()
        let editor = try XCTUnwrap(field.currentEditor() as? NSTextView)
        XCTAssertEqual(try panel().frame, corner(of: field))
        var wasOutside = false
        for word in 1...30 {
            editor.insertText("word\(word) ", replacementRange: editor.selectedRange())
            runTurns()
            let mic = try panel().frame
            XCTAssertFalse(Self.glyphRects(of: editor).contains { $0.intersects(mic) }, "word \(word)")
            wasOutside = wasOutside || mic.minX >= window.convertToScreen(field.convert(field.bounds, to: nil)).maxX
        }
        XCTAssertTrue(wasOutside, "the text reached the corner")
        XCTAssertNotNil(editor.textLayoutManager, "still TextKit 2")

        // Deleted letter by letter: inside again only once clear by one mic width.
        let inside = corner(of: field)
        var stayedOutside = false
        while editor.string.utf16.count > 1, try !stayedOutside || panel().frame != inside {
            editor.deleteBackward(nil)
            runTurns()
            let caret = editor.firstRect(forCharacterRange: editor.selectedRange(), actualRange: nil).minX + 1
            if caret <= inside.minX - inside.width {
                XCTAssertEqual(try panel().frame, inside, "clear by a mic width")
            } else {
                XCTAssertNotEqual(try panel().frame, inside, "\(inside.minX - caret) pt clear")
                stayedOutside = stayedOutside || caret < inside.minX
            }
        }
        XCTAssertTrue(stayedOutside, "the text was clear of the corner by less than a mic width")
        XCTAssertGreaterThan(editor.string.utf16.count, 1, "back before the field was empty")

        editor.selectAll(nil)
        editor.insertText("", replacementRange: editor.selectedRange())
        runTurns()
        XCTAssertEqual(try panel().frame, corner(of: field), "back in the empty field")
    }

    /// The app setting the text posts only a selection change; an edit away
    /// from the caret posts only a text change.
    func testTextChangedWithoutTypingMovesTheMic() throws {
        let (_, field) = try focusedField()
        let editor = try XCTUnwrap(field.currentEditor() as? NSTextView)
        // One word: a wrapped line could end just before the mic.
        let long = String(repeating: "w", count: 40)
        editor.string = long
        runTurns()
        XCTAssertNotEqual(try panel().frame, corner(of: field), "the app set a long text")
        editor.string = "w"
        editor.setSelectedRange(NSRange(location: 0, length: 0))
        runTurns()
        XCTAssertEqual(try panel().frame, corner(of: field))
        editor.textStorage?.append(NSAttributedString(string: long, attributes: editor.typingAttributes))
        editor.didChangeText()
        runTurns()
        XCTAssertEqual(editor.selectedRange(), NSRange(location: 0, length: 0))
        XCTAssertNotEqual(try panel().frame, corner(of: field), "text was added after the caret")
    }

    /// The text and the caret as TextKit 2 and TextKit 1 lay them out.
    func testTextRectsAreTheVisibleLinesAndTheCaret() throws {
        let scroll = NSTextView.scrollableTextView()
        scroll.frame = NSRect(x: 20, y: 20, width: 200, height: 60)
        let text = try XCTUnwrap(scroll.documentView as? NSTextView)
        let window = makeWindow([scroll])
        text.string = String(repeating: "word ", count: 400) + "\n\nlast\n"
        for textKit in [2, 1] {
            if textKit == 1 { XCTAssertNotNil(text.layoutManager) }
            for end in [0, text.string.utf16.count] {
                text.setSelectedRange(NSRange(location: end, length: 0))
                text.scrollRangeToVisible(text.selectedRange())
                let rects = DictationTextRects.rects(of: text)
                let visible = window.convertToScreen(scroll.convert(scroll.bounds, to: nil))
                let glyphs = Self.glyphRects(of: text)
                let message = "TextKit \(textKit), caret at \(end)"
                XCTAssertFalse(glyphs.isEmpty, message)
                XCTAssertTrue(rects.allSatisfy(visible.contains), message)
                XCTAssertTrue(glyphs.allSatisfy { glyph in rects.contains { $0.insetBy(dx: -1, dy: -1).contains(glyph) } }, message)
                let caret = text.firstRect(forCharacterRange: text.selectedRange(), actualRange: nil)
                XCTAssertTrue(rects.contains { abs($0.minX - caret.minX) < 1 && abs($0.midY - caret.midY) < 2 }, message)
                XCTAssertLessThan(rects.count, 10, message)
            }
            XCTAssertEqual(text.textLayoutManager != nil, textKit == 2, "reading the rects does not change TextKit")
        }
    }

    func testCommentTextEditorKeepsRoom() throws {
        let words = String(repeating: "full line of text ", count: 10)
        let hosted = NSHostingView(rootView: CommentTextEditor(text: .constant(words)).frame(width: 300))
        hosted.frame = NSRect(x: 10, y: 10, width: 300, height: 130)
        let window = makeWindow([hosted])
        settle(hosted)
        let editor = try XCTUnwrap(Self.first(NSTextView.self, in: hosted))
        let scroll = try XCTUnwrap(editor.enclosingScrollView)
        XCTAssertEqual(scroll.frame.width, 300 - DictationMicMetrics.room)
        focus(editor, in: window)

        let mic = try panel().frame
        let anchor = window.convertToScreen(scroll.convert(scroll.bounds, to: nil))
        let well = window.convertToScreen(hosted.convert(hosted.bounds, to: nil))
        XCTAssertEqual(mic.size, CGSize(width: DictationMicMetrics.size, height: DictationMicMetrics.size))
        XCTAssertGreaterThanOrEqual(mic.minX, anchor.maxX, "in the room, right of the text")
        XCTAssertEqual(mic.maxX, well.maxX - DictationMicMetrics.inset)
        XCTAssertEqual(mic.minY, anchor.minY + DictationMicMetrics.inset)
        let glyphs = Self.glyphRects(of: editor)
        XCTAssertGreaterThan(glyphs.map(\.maxX).max() ?? 0, anchor.maxX - 60, "the lines are full")
        XCTAssertFalse(glyphs.contains { $0.intersects(mic) })
        // The height is measured at the narrower width: every line shows.
        XCTAssertEqual(glyphs.count, words.utf16.count)
        XCTAssertGreaterThan(scroll.frame.height, 60)
    }

    func testAccessibilityLabelAndTooltip() throws {
        _ = try focusedField()
        let mic = try mic()
        XCTAssertTrue(mic.isAccessibilityElement())
        XCTAssertEqual(mic.accessibilityLabel(), "Dictate")
        XCTAssertEqual(mic.accessibilityRole(), .button)
        XCTAssertEqual(mic.toolTip, "Dictate with macOS")
        XCTAssertTrue(mic.acceptsFirstMouse(for: nil))
    }

    // MARK: - Dictation is off

    func testEveryClickSendsTheStartEvenWhenThePopoverShows() throws {
        _ = try focusedField()
        try click(mic())
        XCTAssertEqual(sends, 1)
        XCTAssertTrue(popovers.isEmpty, "macOS offers it by itself at the first click")
        try click(mic())
        XCTAssertEqual(sends, 2)
        XCTAssertEqual(popovers.count, 1)
        let popover = try XCTUnwrap(popovers.last)
        XCTAssertTrue(popover.isShown)
        XCTAssertTrue(popover.anchor === (try mic()))
        XCTAssertEqual(popover.behavior, .transient)
    }

    /// The app cannot tell why macOS refused, and the way out is the same.
    func testARefusedStartAlsoLeadsToThePopover() throws {
        accepts = false
        _ = try focusedField()
        try click(mic())
        try click(mic())
        XCTAssertEqual(popovers.count, 1)
    }

    func testNoPopoverWhenDictationIsOnOrTextCame() throws {
        preference = 1
        let (_, field) = try focusedField()
        try click(mic())
        try click(mic())
        XCTAssertTrue(popovers.isEmpty, "on: the text is on its way")
        preference = 0
        field.currentEditor()?.insertText("a")
        runTurns()
        try click(mic())
        XCTAssertTrue(popovers.isEmpty, "text came")
        try click(mic())
        XCTAssertEqual(popovers.count, 1)
    }

    /// macOS showed its own window about dictation: the count starts anew.
    func testTheAppGoingInactiveResetsTheCount() throws {
        _ = try focusedField()
        try click(mic())
        NotificationCenter.default.post(name: NSApplication.didResignActiveNotification, object: NSApp)
        try click(mic())
        XCTAssertTrue(popovers.isEmpty)
        try click(mic())
        XCTAssertEqual(popovers.count, 1)
    }

    func testTheMicStaysWhileItsOwnPopoverIsKey() throws {
        let (window, field) = try fieldWithPopover()
        let popover = try XCTUnwrap(popovers.last)
        XCTAssertTrue(controller?.target?.anchor === field)
        XCTAssertTrue(try panel().parent === window)
        XCTAssertTrue(popover.isShown)

        popover.close() // Esc, or a click elsewhere
        XCTAssertEqual(window.madeKey, 1, "the keyboard is back in the field's window")
        runTurns()
        XCTAssertTrue(controller?.target?.anchor === field)
        XCTAssertNotNil(field.currentEditor())
        XCTAssertTrue(window.firstResponder === field.currentEditor())
        XCTAssertNotNil(presenter?.host)
    }

    /// The start goes to the key window, so the popover has to go first.
    func testAClickWhileThePopoverIsKeyStartsInTheField() throws {
        let (window, field) = try fieldWithPopover()
        let first = try XCTUnwrap(popovers.last)
        XCTAssertEqual(sends, 2)
        try click(mic())
        XCTAssertEqual(sends, 3, "sent once")
        XCTAssertEqual(window.madeKey, 1)
        XCTAssertFalse(first.isShown)
        XCTAssertTrue(controller?.target?.anchor === field)
        XCTAssertEqual(popovers.map(\.isShown), [false, true], "still no text: the new one shows")
    }

    func testOnlyItsOwnPopoverKeepsTheMic() throws {
        let (window, _) = try fieldWithPopover()
        let popover = try XCTUnwrap(popovers.last)
        let popoverWindow = try XCTUnwrap(NSClassFromString("_NSPopoverWindow") as? NSWindow.Type)
        let field = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let foreign = makeWindow([field], type: popoverWindow)
        XCTAssertEqual(try [XCTUnwrap(popover.window), foreign, window, panel()].map { controller?.ownsWindow($0) }, [true, false, false, false])
        XCTAssertEqual(try [XCTUnwrap(popover.window), foreign, window, panel()].map(\.isDictationPopover), [true, false, false, false])

        try resignKey(XCTUnwrap(popover.window))
        focus(field, in: foreign)
        XCTAssertTrue(controller?.target?.anchor === field)
        XCTAssertFalse(popover.isShown)
        XCTAssertEqual(window.madeKey, 0, "the keyboard stays where the user put it")
        try click(mic())
        XCTAssertEqual(popovers.count, 1, "a first click there")
    }

    /// The popover may close after it lost the keyboard and before the next window has it.
    func testAPopoverThatLostTheKeyboardDoesNotTakeItBack() throws {
        let (window, _) = try fieldWithPopover()
        let popover = try XCTUnwrap(popovers.last)
        try resignKey(XCTUnwrap(popover.window))
        popover.close()
        XCTAssertEqual(window.madeKey, 0)
    }

    func testClosingTheFieldsWindowClosesThePopover() throws {
        let (window, _) = try fieldWithPopover()
        weak let left = popovers.last
        XCTAssertEqual(left?.isShown, true)
        window.close()
        XCTAssertEqual(popovers.last?.isShown, false)
        XCTAssertEqual(window.madeKey, 0, "a closing window does not get the keyboard")
        runTurns()
        XCTAssertNil(presenter?.host)
        XCTAssertNil(controller?.target)
        autoreleasepool { popovers = [] }
        XCTAssertNil(left)
    }

    func testAFieldThatGoesAwayClosesThePopover() throws {
        let (window, field) = try fieldWithPopover()
        field.removeFromSuperview()
        runTurns()
        XCTAssertEqual(popovers.last?.isShown, false)
        XCTAssertEqual(window.madeKey, 1, "its window is still there")
        XCTAssertNil(presenter?.host)
        XCTAssertNil(controller?.target)
    }

    /// The popover would point at a mic that is not there.
    func testAFieldThatScrollsOutClosesThePopover() throws {
        let (window, field) = try fieldWithPopover()
        field.setFrameOrigin(NSPoint(x: 20, y: -100))
        runTurns()
        XCTAssertNil(presenter?.host)
        XCTAssertEqual(popovers.last?.isShown, false)
        XCTAssertEqual(window.madeKey, 1)
    }

    func testAnotherTargetClosesThePopoverAndResetsTheCount() throws {
        let (window, field) = try fieldWithPopover()
        let other = NSTextField(frame: NSRect(x: 20, y: 60, width: 200, height: 22))
        window.contentView?.addSubview(other)
        window.makeFirstResponder(other)
        runTurns()
        XCTAssertTrue(controller?.target?.anchor === other)
        XCTAssertEqual(popovers.last?.isShown, false)
        XCTAssertNotNil(presenter?.host)
        try click(mic())
        XCTAssertEqual(popovers.count, 1, "a first click in this field")
        window.makeFirstResponder(field)
        runTurns()
        try click(mic())
        XCTAssertEqual(popovers.count, 1, "and a first one again in the old field")
        try click(mic())
        XCTAssertEqual(popovers.count, 2)
    }

    func testADroppedPresenterTakesThePopoverAlong() throws {
        _ = try fieldWithPopover()
        autoreleasepool { presenter = nil }
        XCTAssertEqual(popovers.last?.isShown, false)
    }

    func testThePopoverButtonOpensSettings() throws {
        let (window, _) = try fieldWithPopover()
        let popover = try XCTUnwrap(popovers.last)
        let view = try XCTUnwrap(popover.contentViewController as? NSHostingController<TurnOnDictationView>).rootView
        XCTAssertNoThrow(try view.inspect().find(text: "Turn on Dictation"))
        XCTAssertNoThrow(try view.inspect().find(text: "macOS dictation is off. Turn it on in System Settings → Keyboard."))
        settingsOpen = false
        var closed = 0
        let keyLoss = KeyLossRule(keyWindow: { nil }, schedule: { $0() })
        try view.inspect().find(button: "Open Settings").tap()
        keyLoss.panelLostKey(window) { _ in closed += 1 }
        XCTAssertEqual(closed, 1, "a refused open leaves no exception for the panel behind it")
        XCTAssertEqual(settingsOpened, 1)
        XCTAssertTrue(popover.isShown, "nothing opened: the text still says where to go")
        settingsOpen = true
        try view.inspect().find(button: "Open Settings").tap()
        XCTAssertEqual(settingsOpened, 2)
        keyLoss.panelLostKey(window) { _ in closed += 1 }
        XCTAssertEqual(closed, 1, "the panel waits for the person to come back")
        XCTAssertFalse(popover.isShown)
        XCTAssertEqual(window.madeKey, 1)
        XCTAssertEqual(sends, 2)
    }

    func testRightClickOffersDictationSettings() throws {
        let (window, _) = try focusedField()
        let editor = window.firstResponder
        let event = try XCTUnwrap(NSEvent.mouseEvent(
            with: .rightMouseDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: 0,
            context: nil, eventNumber: 0, clickCount: 1, pressure: 1
        ))
        let menu = try XCTUnwrap(mic().menu(for: event))
        XCTAssertEqual(menu.items.map(\.title), ["Open Dictation Settings…"])
        var closed = 0
        let keyLoss = KeyLossRule(keyWindow: { nil }, schedule: { $0() })
        menu.performActionForItem(at: 0)
        keyLoss.panelLostKey(window) { _ in closed += 1 }
        XCTAssertEqual(closed, 0, "the panel waits for the person to come back")
        XCTAssertEqual(settingsOpened, 1)
        XCTAssertEqual(sends, 0)
        XCTAssertTrue(popovers.isEmpty)
        XCTAssertTrue(window.firstResponder === editor)
    }

    // MARK: - Helpers

    /// Two clicks brought no text: the popover shows and is the key window.
    private func fieldWithPopover() throws -> (KeyWindow, NSTextField) {
        let field = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let window = try XCTUnwrap(makeWindow([field], type: KeyWindow.self) as? KeyWindow)
        focus(field, in: window)
        try click(mic())
        try click(mic())
        XCTAssertEqual(popovers.map(\.isShown), [true])
        return (window, field)
    }

    private static func display(x: CGFloat) -> DictationMicDisplays.Display {
        .init(frame: CGRect(x: x, y: 0, width: 1440, height: 900), usable: CGRect(x: x, y: 0, width: 1440, height: 870))
    }

    /// Not in the content view: SwiftUI owns it. In the same window, and
    /// drawn over the content.
    private func assertAboveContent(_ mic: NSView, in window: NSWindow) throws {
        let content = try XCTUnwrap(window.contentView)
        let root = try XCTUnwrap(content.superview)
        XCTAssertTrue(mic.window === window)
        XCTAssertTrue(mic.superview === root)
        let order = root.subviews.compactMap { $0 === mic ? "mic" : $0 === content ? "content" : nil }
        XCTAssertEqual(order, ["content", "mic"])
    }

    private func makeWindow(_ views: [NSView], type: NSWindow.Type = NSWindow.self) -> NSWindow {
        let window = type.init(
            contentRect: NSRect(x: 200, y: 200, width: 320, height: 160), styleMask: [.titled, .resizable],
            backing: .buffered, defer: false
        )
        window.isReleasedWhenClosed = false
        let content = NSView(frame: NSRect(x: 0, y: 0, width: 320, height: 160))
        views.forEach(content.addSubview)
        window.contentView = content
        content.layoutSubtreeIfNeeded()
        // A popover's window sizes its content by itself, here to nothing.
        content.setFrameSize(NSSize(width: 320, height: 160))
        windows.append(window)
        return window
    }

    private func focus(_ view: NSView, in window: NSWindow) {
        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: window)
        XCTAssertTrue(window.makeFirstResponder(view))
        runTurns()
    }

    private func resignKey(_ window: NSWindow) {
        NotificationCenter.default.post(name: NSWindow.didResignKeyNotification, object: window)
    }

    private func focusedField() throws -> (NSWindow, NSTextField) {
        let field = NSTextField(frame: NSRect(x: 20, y: 20, width: 200, height: 22))
        let window = makeWindow([field])
        focus(field, in: window)
        XCTAssertNotNil(presenter?.host)
        return (window, field)
    }

    private func runTurns() {
        while !turns.isEmpty { turns.removeFirst()() }
    }

    /// SwiftUI's layout, and the turn its height is measured on.
    private func settle(_ view: NSView) {
        for _ in 0..<5 {
            view.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date())
        }
    }

    private func panel() throws -> NSPanel {
        guard case .panel(let panel) = try XCTUnwrap(presenter?.host) else {
            throw NotAPanel()
        }
        return panel
    }

    private func mic() throws -> NSView {
        switch try XCTUnwrap(presenter?.host) {
        case .panel(let panel): try XCTUnwrap(Self.first(DictationMicView.self, in: XCTUnwrap(panel.contentView)))
        case .subview(let view): view
        }
    }

    /// The mic inside a one-line field: 18 pt, centred, 6 pt from its right edge.
    private func corner(of field: NSTextField) -> CGRect {
        guard let window = field.window else { return .null }
        let rect = window.convertToScreen(field.convert(field.bounds, to: nil))
        return CGRect(x: rect.maxX - 24, y: rect.minY + 2, width: 18, height: 18)
    }

    /// A click on the view under the pointer, which takes the keyboard if it
    /// accepts it. A window that is not on screen drops mouse events, and a
    /// button tracks the mouse through them, so the press is `performClick`.
    private func click(_ view: NSView) throws {
        let window = try XCTUnwrap(view.window)
        // The window's root view, as AppKit's own hit test: its superview's coordinates are the window's.
        let root = try XCTUnwrap(window.contentView?.superview)
        let point = view.convert(NSPoint(x: view.bounds.midX, y: view.bounds.midY), to: nil)
        let hit = try XCTUnwrap(root.hitTest(point) as? NSButton)
        XCTAssertTrue(hit === view)
        if hit.acceptsFirstResponder { window.makeFirstResponder(hit) }
        hit.performClick(nil)
        runTurns()
    }

    /// Each visible character where the text view says it is, on screen:
    /// not through the code under test.
    private static func glyphRects(of text: NSTextView) -> [CGRect] {
        guard let window = text.window else { return [] }
        let visible = window.convertToScreen(text.convert(text.visibleRect, to: nil))
        return (0..<text.string.utf16.count).compactMap { index in
            let rect = text.firstRect(forCharacterRange: NSRange(location: index, length: 1), actualRange: nil)
                .intersection(visible)
            return rect.isEmpty ? nil : rect
        }
    }

    private static func first<V: NSView>(_ type: V.Type, in view: NSView) -> V? {
        if let match = view as? V { return match }
        return view.subviews.lazy.compactMap { first(type, in: $0) }.first
    }
}

private final class FlippedView: NSView {
    override var isFlipped: Bool { true }
}

/// A window that is full screen, or a sheet, without being on a screen.
private final class SpaceWindow: NSWindow {
    var isFullScreen = false
    weak var over: NSWindow?
    override var sheetParent: NSWindow? { over }
    override var styleMask: NSWindow.StyleMask {
        get { isFullScreen ? super.styleMask.union(.fullScreen) : super.styleMask }
        set { super.styleMask = newValue }
    }
}

/// A window that is not on screen never becomes key: this one says it did.
private final class KeyWindow: NSWindow {
    private(set) var madeKey = 0
    override func makeKey() {
        madeKey += 1
        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: self)
    }
}

/// AppKit shows no popover over a window that is not on screen. This one has
/// a popover's window with the real content, never on screen, and takes and
/// gives up the keyboard as AppKit's does.
private final class FakePopover: NSPopover {
    private(set) var window: NSWindow?
    private(set) weak var anchor: NSView?
    override var isShown: Bool { window != nil }

    override func show(relativeTo positioningRect: NSRect, of positioningView: NSView, preferredEdge: NSRectEdge) {
        guard let type = NSClassFromString("_NSPopoverWindow") as? NSWindow.Type else { return }
        let window = type.init(contentRect: .zero, styleMask: [.borderless], backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = contentViewController?.view
        self.window = window
        anchor = positioningView
        let host = positioningView.window
        NotificationCenter.default.post(name: NSWindow.didResignKeyNotification, object: host?.parent ?? host)
        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: window)
    }

    override func close() {
        guard let window else { return }
        delegate?.popoverWillClose?(Notification(name: NSPopover.willCloseNotification, object: self))
        self.window = nil
        window.close()
    }
}

private struct NotAPanel: Error {}
