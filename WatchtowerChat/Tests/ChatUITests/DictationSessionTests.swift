#if os(macOS)
import AppKit
import SwiftUI
import XCTest
@testable import ChatUI

/// macOS dictation ends when its text is taken. No test turns the microphone on: the notifications are posted by
/// hand and the command is replaced.
@MainActor
final class DictationSessionTests: XCTestCase {
    private var stops = 0
    private var savedStop: (@MainActor () -> Bool)?

    override func setUp() async throws {
        try await super.setUp()
        stops = 0
        savedStop = DictationSession.shared.sendStop
        DictationSession.shared.sendStop = { [weak self] in
            self?.stops += 1
            return true
        }
    }

    override func tearDown() async throws {
        post(DictationSession.didEnd)
        if let savedStop { DictationSession.shared.sendStop = savedStop }
        try await super.tearDown()
    }

    // MARK: - The session

    func testItFollowsWhatMacOSSays() {
        XCTAssertFalse(session.isListening)
        post(DictationSession.didStart)
        XCTAssertTrue(session.isListening)
        post(DictationSession.didEnd)
        XCTAssertFalse(session.isListening, "macOS ended it by itself")
        session.stop()
        XCTAssertEqual(stops, 0, "nothing to stop")
    }

    func testAStopIsSentOnceAndCountsAtOnce() {
        post(DictationSession.didStart)
        session.stop()
        session.stop()
        XCTAssertEqual(stops, 1)
        XCTAssertFalse(session.isListening, "also when macOS never says that it ended")
        post(DictationSession.didStart)
        XCTAssertTrue(session.isListening, "dictation started again")
    }

    /// Else the next click on the mic would start dictation over the running one.
    func testAStopThatCouldNotBeSentLeavesItListening() {
        DictationSession.shared.sendStop = { false }
        post(DictationSession.didStart)
        session.stop()
        XCTAssertTrue(session.isListening)
        post(DictationSession.didEnd)
        XCTAssertFalse(session.isListening)
    }

    func testANotificationFromAnotherThreadIsTakenOnTheMainOne() async {
        await Task.detached {
            NotificationCenter.default.post(name: DictationSession.didStart, object: nil)
        }.value
        await withCheckedContinuation { done in DispatchQueue.main.async { done.resume() } }
        XCTAssertTrue(session.isListening)
    }

    /// Sends nothing: only that this macOS still has the private command.
    func testThisMacOSKnowsTheStopCommand() {
        XCTAssertTrue(NSTextInputContext.instancesRespond(to: DictationSession.stopCommand))
    }

    func testTheCommandIsSentOnlyToAContextThatKnowsIt() {
        final class Context: NSObject {
            var calls = 0
            @objc func halt(_ sender: Any?) { calls += 1 }
        }
        let context = Context()
        XCTAssertTrue(DictationSession.stopDictation(in: context, command: #selector(Context.halt)))
        XCTAssertEqual(context.calls, 1)
        XCTAssertFalse(DictationSession.stopDictation(in: context, command: Selector(("goneInThisMacOS:"))))
        XCTAssertFalse(DictationSession.stopDictation(in: nil))
    }

    // MARK: - What ends it

    func testTakingTheTextEndsDictationAndACopyDoesNot() {
        post(DictationSession.didStart)
        ComposedText.commit(keepsDictation: true)
        ComposedText.commit(keepsDictation: true) {}
        XCTAssertEqual(stops, 0)
        ComposedText.commit()
        XCTAssertEqual(stops, 1)
        post(DictationSession.didStart)
        var stopsAtWork = 0
        ComposedText.commit { stopsAtWork = self.stops }
        XCTAssertEqual(stopsAtWork, 2)
    }

    func testReturnInTheComposerSendsAndEndsDictation() throws {
        var sends = 0
        let (window, view) = try host(ChatComposerField(
            text: .constant("Hello"), isStreaming: false, config: ChatComposerFieldConfig(placeholder: "Ask")
        ) { sends += 1 })
        defer { window.close() }
        post(DictationSession.didStart)
        view.doCommand(by: #selector(NSResponder.insertNewline(_:)))
        XCTAssertEqual([sends, stops], [1, 1])
        XCTAssertTrue(window.firstResponder === view, "the caret stays")
    }

    /// Return there sends nothing, so the person goes on speaking.
    func testReturnInAnEmptyComposerKeepsDictation() throws {
        let (window, view) = try host(ChatComposerField(
            text: .constant(""), isStreaming: false, config: ChatComposerFieldConfig(placeholder: "Ask")
        ) {})
        defer { window.close() }
        post(DictationSession.didStart)
        view.doCommand(by: #selector(NSResponder.insertNewline(_:)))
        XCTAssertEqual(stops, 0)
    }

    func testReturnInAOneLineFieldEndsDictation() throws {
        try checkReturn(in: TextField("Tag", text: .constant("Hello")))
    }

    func testReturnInAGrowingFieldEndsDictation() throws {
        try checkReturn(in: TextField("Note", text: .constant("Hello"), axis: .vertical))
    }

    func testLeavingAFieldIsNotASubmit() {
        post(DictationSession.didStart)
        NotificationCenter.default.post(name: NSControl.textDidEndEditingNotification, object: nil,
                                        userInfo: [NSText.movementUserInfoKey: NSTextMovement.tab.rawValue])
        NotificationCenter.default.post(name: NSControl.textDidEndEditingNotification, object: nil)
        XCTAssertEqual(stops, 0, "macOS ends dictation itself when the focus moves")
    }

    // MARK: - Helpers

    private var session: DictationSession { .shared }

    private func post(_ name: Notification.Name) {
        NotificationCenter.default.post(name: name, object: nil)
    }

    private func checkReturn(in field: some View) throws {
        var submits = 0
        let (window, view) = try host(field.onSubmit { submits += 1 })
        defer { window.close() }
        post(DictationSession.didStart)
        view.doCommand(by: #selector(NSResponder.insertNewline(_:)))
        XCTAssertEqual([submits, stops], [1, 1])
    }

    /// The view in a window that is never put on screen, its text focused.
    private func host(_ root: some View) throws -> (NSWindow, NSTextView) {
        let host = NSHostingView(rootView: root)
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 480, height: 300), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = host
        for _ in 0..<5 {
            host.layoutSubtreeIfNeeded()
            RunLoop.main.run(mode: .default, before: Date())
        }
        func find(_ view: NSView) -> NSView? {
            view is NSTextView || view is NSTextField ? view : view.subviews.lazy.compactMap(find).first
        }
        XCTAssertTrue(window.makeFirstResponder(try XCTUnwrap(find(host))))
        return (window, try XCTUnwrap(window.firstResponder as? NSTextView))
    }
}
#endif
