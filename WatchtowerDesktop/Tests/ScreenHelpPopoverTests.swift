import AppKit
import ChatUI
import DesignKit
import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import WebKit
import XCTest

/// The "?" card's real popover (quiet start spec §4.1): the menu's top row in a window, met by events made here and
/// handed to `NSApp`, as the app's own event loop does. No event leaves the process. A test process is not active, so
/// no window is really key: the window only says it is, which gives the web page its focus.
@MainActor
final class ScreenHelpPopoverTests: XCTestCase {
    private var path = ""
    private var app: AppState!
    private var window: NSWindow!
    private var web: WKWebView!
    private var menuBefore: NSMenu?
    private let engine = HelpChatEngine()
    private let page = PageLog()

    override func setUp() async throws {
        let shared = NSApplication.shared
        menuBefore = shared.mainMenu
        let (manager, path) = try TestDatabase.createDatabaseManager()
        self.path = path
        let suite = "ScreenHelpPopoverTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { defaults.removePersistentDomain(forName: suite) }
        app = AppState.isolated()
        app.databaseManager = manager
        app.chatEnvironment = ChatEnvironment(client: engine, defaults: defaults)
        app.helpChat.openURL = { _ in }
        app.helpChat.keyWindow = { [weak self] in self?.window }
        app.screenHelp.provider = { "claude" }
        app.screenHelp.locateTool = { _ in .found("/opt/acme/claude") }
        app.selectedDestination = .workbench
        try show()
    }

    override func tearDown() async throws {
        app.closeScreenHelp()
        window?.contentView = nil
        window?.close()
        NSApp.mainMenu = menuBefore
        for chat in [app.chatViewModel, app.helpViewModel].compactMap({ $0 }) {
            chat.conversation.stop()
            chat.list.stop()
        }
        app = nil
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Tests

    func testAClickOnTheButtonOpensTheCardAndTheNextOneClosesIt() throws {
        try open()
        try click(try button())
        waitUntilClosed("the second click")
        try open()
        XCTAssertEqual(page.lines.filter { $0.hasPrefix("toggle") }, [])
    }

    /// The field takes the keyboard as the card opens: Esc comes to it, with and without words in it.
    func testEscClosesTheCardAlsoWhileTheFieldIsEdited() throws {
        for typed in ["", "why"] {
            try open()
            let field = try XCTUnwrap(popover?.firstResponder as? NSTextView, "the field is edited")
            for letter in typed { try key(String(letter), code: 0) }
            pump { field.string == typed }
            XCTAssertEqual(field.string, typed)
            try key("\u{1b}", code: 53)
            waitUntilClosed("Esc after \"\(typed)\"")
        }
        XCTAssertTrue(engine.turns.isEmpty)
    }

    func testAClickOutsideClosesTheCard() throws {
        try open()
        try click(NSPoint(x: 500, y: 100))
        waitUntilClosed("a click in the web view beside the menu")
    }

    /// ⌘/ in the editor toggles a comment, also when the card took the keyboard from it meanwhile.
    func testCommandSlashOverTheCardStillReachesTheEditor() throws {
        try giveTheEditorTheKeyboard("t")
        try open()
        try key("/", code: 44, flags: .command)
        pump { self.toggled != nil }
        XCTAssertEqual(toggled, "toggle true")
        waitUntilClosed("⌘/")
        XCTAssertNil(app.chatPanel, "the editor took it")
    }

    /// The page has the keyboard but not in its text (the find field): the panel opens, as without the card.
    func testCommandSlashOverTheCardOpensThePanelWhenTheTextHadNoKeyboard() throws {
        try giveTheEditorTheKeyboard("find")
        try open()
        try key("/", code: 44, flags: .command)
        waitUntilClosed("⌘/")
        pump { self.app.chatPanel != nil }
        XCTAssertEqual(toggled, "toggle false")
        XCTAssertEqual(app.chatPanel, .ask)
    }

    // MARK: - Helpers

    private var popover: NSWindow? { window.childWindows?.first { $0.isVisible } }
    private var toggled: String? { page.lines.last { $0.hasPrefix("toggle") } }

    private func open(line: UInt = #line) throws {
        try click(try button())
        // The field has the keyboard: the popover is all there.
        pump { self.popover?.firstResponder is NSTextView }
        XCTAssertTrue(app.isScreenHelpShown, line: line)
        XCTAssertNotNil(popover, line: line)
    }

    /// The popover goes, and nothing the same event caused brings it back.
    private func waitUntilClosed(_ what: String, line: UInt = #line) {
        pump { !self.app.isScreenHelpShown && self.popover == nil }
        for _ in 0..<20 { turn() }
        XCTAssertFalse(app.isScreenHelpShown, what, line: line)
        XCTAssertNil(popover, what, line: line)
    }

    private func giveTheEditorTheKeyboard(_ element: String) throws {
        pump { self.page.lines.contains("ready") }
        XCTAssertTrue(window.makeFirstResponder(web))
        var done = false
        web.evaluateJavaScript("document.getElementById('\(element)').focus(); 0") { _, _ in done = true }
        pump { done }
        XCTAssertTrue(app.webViewWithKeyboard() === web)
    }

    private func show() throws {
        let config = WKWebViewConfiguration()
        config.userContentController.add(page, name: "log")
        web = WKWebView(frame: NSRect(x: 180, y: 0, width: 520, height: 400), configuration: config)
        let row = NSHostingView(rootView: SidebarTopRow(showMenu: .constant(true)).environment(app)
            .frame(width: 180, height: 400, alignment: .top))
        row.frame = NSRect(x: 0, y: 0, width: 180, height: 400)
        let content = NSView(frame: NSRect(x: 0, y: 0, width: 700, height: 400))
        content.addSubview(row)
        content.addSubview(web)
        window = AlwaysKeyWindow(contentRect: content.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = content
        window.orderFront(nil)
        let menu = NSMenu()
        let item = NSMenuItem()
        item.submenu = NSMenu()
        let ask = NSMenuItem(title: "Ask Watchtower…", action: #selector(ask), keyEquivalent: "/")
        ask.target = self
        item.submenu?.addItem(ask)
        menu.addItem(item)
        NSApp.mainMenu = menu
        // What Monaco does: its text has the focus between the page's focus and blur, and `focus()` reads it from the
        // page's active element at once (`focusTextArea`, `refreshFocusState`).
        web.loadHTMLString("""
        <textarea id="t" class="inputarea"></textarea><input id="find"><script>
        var t = document.getElementById('t'), has = false, log = function (m) { webkit.messageHandlers.log.postMessage(m); };
        t.addEventListener('focus', function () { has = true; log('focus'); });
        t.addEventListener('blur', function () { has = false; log('blur'); });
        window.wt = { focus: function () { t.focus(); has = document.activeElement === t; },
                      toggleComment: function () { log('toggle ' + has); return has; } };
        log('ready');
        </script>
        """, baseURL: nil)
    }

    @objc private func ask() { app.askWatchtower() }

    /// The app's event loop until `done`, at most five seconds.
    private func pump(until done: () -> Bool) {
        let end = Date(timeIntervalSinceNow: 5)
        while !done(), Date() < end { turn() }
    }

    private func turn() {
        let soon = Date(timeIntervalSinceNow: 0.01)
        if let event = NSApp.nextEvent(matching: .any, until: soon, inMode: .default, dequeue: true) { NSApp.sendEvent(event) }
    }

    private func button() throws -> NSPoint {
        func collect(_ element: AnyObject) -> [AnyObject] {
            [element] + (element.accessibilityChildren?() ?? []).flatMap { collect($0 as AnyObject) }
        }
        let flag = NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface")
        (NSApp as AnyObject).accessibilitySetValue?(true, forAttribute: flag)
        defer { (NSApp as AnyObject).accessibilitySetValue?(false, forAttribute: flag) }
        let found = collect(try XCTUnwrap(window.contentView?.subviews.first)).first {
            $0.accessibilityRole?() == .button && $0.accessibilityLabel?() == "Help with this screen"
        }
        let frame = try XCTUnwrap(found?.accessibilityFrame?())
        return window.convertPoint(fromScreen: NSPoint(x: frame.midX, y: frame.midY))
    }

    private func click(_ point: NSPoint) throws {
        for type in [NSEvent.EventType.leftMouseDown, .leftMouseUp] {
            NSApp.postEvent(try XCTUnwrap(NSEvent.mouseEvent(
                with: type, location: point, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                windowNumber: window.windowNumber, context: nil, eventNumber: 0, clickCount: 1,
                pressure: type == .leftMouseDown ? 1 : 0)), atStart: false)
        }
    }

    private func key(_ characters: String, code: UInt16, flags: NSEvent.ModifierFlags = []) throws {
        let target = try XCTUnwrap(popover ?? window)
        for type in [NSEvent.EventType.keyDown, .keyUp] {
            NSApp.postEvent(try XCTUnwrap(NSEvent.keyEvent(
                with: type, location: .zero, modifierFlags: flags, timestamp: ProcessInfo.processInfo.systemUptime,
                windowNumber: target.windowNumber, context: nil, characters: characters,
                charactersIgnoringModifiers: characters, isARepeat: false, keyCode: code)), atStart: false)
        }
    }

    private final class PageLog: NSObject, WKScriptMessageHandler {
        var lines: [String] = []
        func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
            lines.append(message.body as? String ?? "?")
        }
    }
}
