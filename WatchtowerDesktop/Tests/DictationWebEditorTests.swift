import AppKit
import GRDB
import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WebKit
import WatchtowerTestSupport
import XCTest

/// The app's side of the mic in the code editor and the recipe editor: the
/// page's focus reports go through the real coordinators to the real
/// controller. The page itself is in `CodeEditorPageTests`. Key changes are
/// posted, because a test window is never ordered in; the next main-loop
/// turn is a queue the test runs.
@MainActor
final class DictationWebEditorTests: XCTestCase {
    private var turns: [@MainActor () -> Void] = []
    private var sends = 0
    private var controller: DictationMicController?
    private var windows: [NSWindow] = []
    private var defaults = UserDefaults.standard
    private var suite = ""
    private var folder = FileManager.default.temporaryDirectory

    override func setUp() async throws {
        try await super.setUp()
        suite = "DictationWebEditorTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent(suite)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        for name in ["a.txt", "b.txt"] {
            try "short\n".write(to: folder.appendingPathComponent(name), atomically: true, encoding: .utf8)
        }
        let dictation = MacDictation(
            isAvailable: { true },
            send: { [weak self] in
                self?.sends += 1
                return true
            },
            preference: { nil },
            openSettings: { true }
        )
        let controller = DictationMicController(dictation: dictation, defaults: defaults) { [weak self] in
            self?.turns.append($0)
        }
        controller.start()
        self.controller = controller
    }

    override func tearDown() async throws {
        controller?.stop()
        controller = nil
        turns = []
        windows.forEach { $0.close() }
        windows = []
        defaults.removePersistentDomain(forName: suite)
        try? FileManager.default.removeItem(at: folder)
        try await super.tearDown()
    }

    // MARK: - The target

    func testAnEditableReportWithTheKeyboardMakesTheStripTheTarget() throws {
        for editor in try editors() {
            focus(editor)
            XCTAssertNil(controller?.target, "\(editor.name): a page that reported nothing takes no text")
            editor.report(on: true)
            runTurns()
            XCTAssertTrue(controller?.target?.anchor === editor.strip, editor.name)
            XCTAssertTrue(controller?.target?.view === editor.webView, editor.name)
            editor.report(on: false)
            runTurns()
            XCTAssertNil(controller?.target, "\(editor.name): blurred, or turned read-only in place")
        }
    }

    func testAnEditableReportWithoutTheKeyboardShowsNothing() throws {
        for editor in try editors() {
            focus(editor)
            editor.window.makeFirstResponder(nil)
            editor.report(on: true)
            runTurns()
            XCTAssertNil(controller?.target, editor.name)
            editor.window.makeFirstResponder(editor.webView)
            runTurns()
            XCTAssertNotNil(controller?.target, "\(editor.name): the page keeps its report while another view types")
        }
    }

    func testFocusAloneStartsNothing() throws {
        for editor in try editors() {
            focus(editor)
            editor.report(on: true)
            runTurns()
            XCTAssertNotNil(controller?.target, editor.name)
        }
        XCTAssertEqual(sends, 0)
    }

    func testAnEditorWithoutAStripHasNoMic() throws {
        let editor = try codeEditor()
        focus(editor)
        editor.report(on: true)
        editor.webView.strip = nil
        runTurns()
        XCTAssertNil(controller?.target)
    }

    // MARK: - The editor is gone

    func testAReloadClearsTheReport() throws {
        for editor in try editors() {
            focusAndReport(editor)
            editor.delegate.webView?(editor.webView, didCommit: nil)
            XCTAssertFalse(editor.webView.hasEditableFocus, editor.name)
            runTurns()
            XCTAssertNil(controller?.target, editor.name)
        }
    }

    func testADeadWebProcessClearsTheReport() throws {
        for editor in try editors() {
            focusAndReport(editor)
            editor.delegate.webViewWebContentProcessDidTerminate?(editor.webView)
            XCTAssertFalse(editor.webView.hasEditableFocus, editor.name)
            runTurns()
            XCTAssertNil(controller?.target, editor.name)
        }
    }

    func testRemovingTheFocusedWebViewClearsTheTarget() throws {
        for editor in try editors() {
            focusAndReport(editor)
            editor.webView.removeFromSuperview()
            runTurns()
            XCTAssertNil(controller?.target, editor.name)
            XCTAssertFalse(controller?.startInTarget() ?? true, editor.name)
        }
    }

    // MARK: - Shown again

    /// The first editor's cleanup runs in a later turn, when the page may
    /// already have its next one: the page's posts must still arrive.
    func testAPageShownAgainStillReports() async throws {
        let files = makeCenter()
        let codePage = DictationWebView.editorPage()
        let code = (0..<2).map { _ in
            MonacoEditorView.Coordinator(files: files, project: project, root: project.mainCodeRoot)
        }
        code[0].attach(codePage)
        code[0].dismantle(codePage)
        code[1].attach(codePage)
        await assertAPostArrives(codePage, "code")

        let buffers = (0..<2).map { RecipeBufferModel(automationID: Int64($0), text: "short", contentHash: "h") }
        let recipePage = DictationWebView.editorPage()
        let recipe = buffers.map { RecipePageView.Coordinator(buffer: $0, readOnly: false, path: "digest.md") }
        recipe[0].attach(recipePage)
        recipe[0].dismantle(recipePage)
        recipe[1].attach(recipePage)
        await assertAPostArrives(recipePage, "recipe")
        // Both editors are alive and share the page: only the new one may take its posts.
        _ = try await recipePage.evaluateJavaScript(
            "window.webkit.messageHandlers.wt.postMessage({ type: 'error', message: 'here' }); 0"
        )
        await untilObserved { buffers.contains { $0.pageError != nil } }
        XCTAssertEqual(buffers.map(\.pageError), [nil, "here"])
        withExtendedLifetime((code, recipe)) {}
    }

    func testTheStripComesAndGoesOverOneWebView() throws {
        let host = hostToggled()
        let webView = try XCTUnwrap(webViews(in: host).first)
        XCTAssertEqual(strips(in: host).count, 1)
        show(.init(canEdit: false), in: host)
        XCTAssertEqual(strips(in: host), [])
        XCTAssertNil(webView.strip)
        show(.init(), in: host)
        XCTAssertEqual(strips(in: host).count, 1)
        XCTAssertTrue(webViews(in: host).first === webView, "a remade page would lose the undo history")
    }

    func testAnEditorShownAgainHasANewWebView() async throws {
        let host = hostToggled()
        let released = XCTestExpectation(description: "the old web view is released")
        weak var old: DictationWebView?
        try autoreleasepool {
            let webView = try XCTUnwrap(webViews(in: host).first)
            objc_setAssociatedObject(webView, &releaseKey, ReleaseSignal(released), .OBJC_ASSOCIATION_RETAIN)
            old = webView
            show(.init(isShown: false), in: host)
            XCTAssertEqual(webViews(in: host), [])
            show(.init(), in: host)
            let new = try XCTUnwrap(webViews(in: host).first)
            XCTAssertFalse(new === webView)
            XCTAssertTrue(new.strip === strips(in: host).first)
        }
        let result = await XCTWaiter().fulfillment(of: [released], timeout: 10)
        XCTAssertEqual(result, .completed)
        XCTAssertNil(old)
    }

    /// Posts from the web view's own (empty) document, through WebKit.
    private func assertAPostArrives(_ page: DictationWebView, _ name: String) async {
        let arrived = XCTNSNotificationExpectation(name: DictationWebView.focusChanged, object: page)
        do {
            // A round trip to the page: the first editor's cleanup has run by then.
            _ = try await page.evaluateJavaScript("0")
            _ = try await page.evaluateJavaScript(
                "window.webkit.messageHandlers.wt.postMessage({ type: 'editable', on: true }); 0"
            )
        } catch {
            return XCTFail("\(name): the page has no message handler: \(error)")
        }
        let result = await XCTWaiter().fulfillment(of: [arrived], timeout: 10)
        XCTAssertEqual(result, .completed, name)
        XCTAssertTrue(page.hasEditableFocus, name)
    }

    private func hostToggled() -> NSHostingView<ToggledEditor> {
        let host = NSHostingView(rootView: ToggledEditor())
        host.frame = NSRect(x: 0, y: 0, width: 400, height: 300)
        emptyWindow().contentView = host
        host.layoutSubtreeIfNeeded()
        return host
    }

    private func show(_ editor: ToggledEditor, in host: NSHostingView<ToggledEditor>) {
        host.rootView = editor
        host.layoutSubtreeIfNeeded()
    }

    // MARK: - Learn

    func testLearnComparesTheBufferLength() throws {
        for editor in try editors() {
            defaults.set(false, forKey: LearnInputs.dictationUsedKey)
            focusAndReport(editor)
            XCTAssertEqual(controller?.startInTarget(), true, editor.name)
            editor.type("x")
            XCTAssertFalse(learned, "\(editor.name): shorter than at the start")
            editor.type("a much longer text")
            XCTAssertTrue(learned, editor.name)
        }
    }

    /// The other tab's file is longer, but nothing was dictated into it.
    func testAnotherFileIsAnotherField() throws {
        let editor = try codeEditor()
        focusAndReport(editor)
        XCTAssertEqual(controller?.startInTarget(), true)
        editor.showOther()
        runTurns()
        XCTAssertTrue(controller?.target?.anchor === editor.strip, "the mic stays")
        editor.type("a much longer text")
        XCTAssertFalse(learned)
    }

    // MARK: - The strip

    func testTheStripShowsOnlyForAnEditableEditor() throws {
        let buffer = RecipeBufferModel(automationID: 1, text: "log(1)", contentHash: "h")
        let recipe = host(RecipeEditorView(buffer: buffer, readOnly: false, slug: "digest"))
        let strip = try XCTUnwrap(strips(in: recipe).first)
        let webView = try XCTUnwrap(webViews(in: recipe).first)
        XCTAssertEqual(strip.frame.height, 30)
        XCTAssertEqual(strip.frame.width, 400)
        XCTAssertEqual(webView.frame.height, 270, "the code gives the room, it is not covered")
        XCTAssertTrue(webView.strip === strip)

        let saving = host(RecipeEditorView(buffer: buffer, readOnly: true, slug: "digest"))
        XCTAssertEqual(strips(in: saving).count, 1, "nothing jumps while a save runs")

        let shown = host(RecipeEditorView(buffer: buffer, readOnly: true, slug: "digest", canEdit: false))
        XCTAssertEqual(webViews(in: shown).count, 1)
        XCTAssertEqual(strips(in: shown), [], "RecipeTextDisclosure")

        let files = makeCenter()
        let noFile = host(CodeFilesPaneView(files: files, project: project, root: project.mainCodeRoot))
        XCTAssertEqual(strips(in: noFile), [])
        files.open("a.txt", root: project.mainCodeRoot, preview: false)
        let file = host(CodeFilesPaneView(files: files, project: project, root: project.mainCodeRoot))
        XCTAssertEqual(strips(in: file).map(\.frame.height), [30])
    }

    // MARK: - Editors

    /// One of the two editors with its real coordinator, and what its page says.
    @MainActor
    private struct Editor {
        let name: String
        let window: NSWindow
        let webView: DictationWebView
        let strip: NSView
        let delegate: any WKNavigationDelegate & WKScriptMessageHandler
        let bufferID: () -> String
        let showOther: () -> Void

        func report(on: Bool) { post(["type": "editable", "on": on]) }
        func type(_ text: String) { post(["type": "text", "id": bufferID(), "text": text, "base": 0]) }

        private func post(_ body: [String: Any]) {
            delegate.userContentController(WKUserContentController(), didReceive: PageMessage(body))
        }
    }

    private func editors() throws -> [Editor] { [try codeEditor(), recipeEditor()] }

    private func codeEditor() throws -> Editor {
        let files = makeCenter()
        let root = project.mainCodeRoot
        let buffers = ["a.txt", "b.txt"].map { path in
            files.open(path, root: root, preview: false)
            let buffer = files.buffer(for: root, relPath: path)
            buffer.loadIfNeeded()
            return buffer
        }
        XCTAssertEqual(buffers.map(\.state), [.loaded, .loaded])
        let coordinator = MonacoEditorView.Coordinator(files: files, project: project, root: root)
        let (window, webView, strip) = makeWindow()
        coordinator.attach(webView)
        var active = buffers[0]
        func show(_ buffer: CodeFileBuffer) {
            active = buffer
            coordinator.sync(
                buffers: Dictionary(uniqueKeysWithValues: buffers.map { ($0.id, .init(path: $0.relPath, revision: 0)) }),
                active: buffer.id, reveal: nil, kept: []
            )
        }
        coordinator.userContentController(WKUserContentController(), didReceive: PageMessage(["type": "ready"]))
        show(active)
        return Editor(
            name: "code", window: window, webView: webView, strip: strip, delegate: coordinator,
            bufferID: { active.id }, showOther: { show(buffers[1]) }
        )
    }

    private func recipeEditor() -> Editor {
        let buffer = RecipeBufferModel(automationID: 1, text: "short", contentHash: "h")
        let coordinator = RecipePageView.Coordinator(buffer: buffer, readOnly: false, path: "digest.md")
        let (window, webView, strip) = makeWindow()
        coordinator.attach(webView)
        return Editor(
            name: "recipe", window: window, webView: webView, strip: strip, delegate: coordinator,
            bufferID: { RecipeEditorPageState.modelID(buffer) }, showOther: {}
        )
    }

    private var project: Workbench { Workbench(row: Row(["id": 7, "name": "acme", "folder_path": folder.path])) }

    private func makeCenter() -> CodeFilesCenter {
        CodeFilesCenter(
            defaults: defaults, trash: { _ in }, gitRead: { _ in .noRepository }, gitMinInterval: .zero, watchesFolders: false
        )
    }

    // MARK: - Windows

    private var learned: Bool { defaults.bool(forKey: LearnInputs.dictationUsedKey) }

    private func makeWindow() -> (NSWindow, DictationWebView, NSView) {
        let window = emptyWindow()
        let webView = DictationWebView(frame: NSRect(x: 0, y: 30, width: 400, height: 270))
        let strip = NSView(frame: NSRect(x: 0, y: 0, width: 400, height: 30))
        window.contentView?.addSubview(webView)
        window.contentView?.addSubview(strip)
        webView.strip = strip
        return (window, webView, strip)
    }

    private func emptyWindow() -> NSWindow {
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 400, height: 300), styleMask: .borderless, backing: .buffered, defer: true
        )
        window.isReleasedWhenClosed = false
        windows.append(window)
        return window
    }

    private func focus(_ editor: Editor) {
        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: editor.window)
        XCTAssertTrue(editor.window.makeFirstResponder(editor.webView))
        runTurns()
    }

    private func focusAndReport(_ editor: Editor) {
        focus(editor)
        editor.report(on: true)
        runTurns()
        XCTAssertNotNil(controller?.target, editor.name)
    }

    private func runTurns() {
        while !turns.isEmpty { turns.removeFirst()() }
    }

    private func host(_ view: some View) -> NSView {
        let host = NSHostingView(rootView: view.frame(width: 400, height: 300))
        host.frame = NSRect(x: 0, y: 0, width: 400, height: 300)
        emptyWindow().contentView = host
        host.layoutSubtreeIfNeeded()
        return host
    }

    private func webViews(in view: NSView) -> [DictationWebView] { Self.all(DictationWebView.self, in: view) }
    private func strips(in view: NSView) -> [DictationStripView] { Self.all(DictationStripView.self, in: view) }

    private static func all<V: NSView>(_ type: V.Type, in view: NSView) -> [V] {
        if let match = view as? V { return [match] }
        return view.subviews.flatMap { all(type, in: $0) }
    }
}

/// A recipe editor its host shows, hides or turns into a mere view.
private struct ToggledEditor: View {
    let isShown: Bool
    let canEdit: Bool
    @State private var buffer = RecipeBufferModel(automationID: 1, text: "log(1)", contentHash: "h")

    init(isShown: Bool = true, canEdit: Bool = true) {
        self.isShown = isShown
        self.canEdit = canEdit
    }

    var body: some View {
        VStack {
            if isShown { RecipeEditorView(buffer: buffer, readOnly: false, slug: "digest", canEdit: canEdit) }
        }
        .frame(width: 400, height: 300)
    }
}

nonisolated(unsafe) private var releaseKey: UInt8 = 0

/// Hung on an object, it reports the object's end.
private final class ReleaseSignal {
    private let released: XCTestExpectation

    init(_ released: XCTestExpectation) { self.released = released }

    deinit { released.fulfill() }
}

/// What a page posts, without a page.
private final class PageMessage: WKScriptMessage {
    private let content: [String: Any]

    init(_ content: [String: Any]) {
        self.content = content
        super.init()
    }

    override var body: Any { content }
}
