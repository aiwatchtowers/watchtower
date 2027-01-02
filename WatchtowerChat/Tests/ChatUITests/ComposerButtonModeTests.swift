import XCTest
@testable import ChatUI

/// The composer's round button (#2065 §5): with `sendWhileStreaming` it is Send whenever the field holds something
/// to send, Stop only with an empty field while the agent works (the Workchat, and the AI chat, which queues the
/// message); without it (the embedded chats) Stop while streaming, as before.
final class ComposerButtonModeTests: XCTestCase {
    func testSendWithTextInEveryStateWhenEnabled() {
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: true, sendWhileStreaming: true, canSend: true, canStop: true),
                       .sendButton(active: true))
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: true, sendWhileStreaming: true, canSend: false, canStop: true),
                       .stopButton(active: true))
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: false, sendWhileStreaming: true, canSend: false, canStop: true),
                       .sendButton(active: false))
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: false, sendWhileStreaming: true, canSend: true, canStop: true),
                       .sendButton(active: true))
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: true, sendWhileStreaming: true, canSend: false, canStop: false),
                       .stopButton(active: false))
    }

    func testWithoutSendWhileStreamingStopWhileStreaming() {
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: true, sendWhileStreaming: false, canSend: true, canStop: true),
                       .stopButton(active: true))
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: true, sendWhileStreaming: false, canSend: true, canStop: false),
                       .stopButton(active: false))
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: false, sendWhileStreaming: false, canSend: true, canStop: true),
                       .sendButton(active: true))
        XCTAssertFalse(ChatComposerFieldConfig(placeholder: "").sendWhileStreaming)
    }

    /// A moment's pause (a file attaches) keeps Send under the pointer; an empty or blocked field shows Stop as before.
    func testAPausedSendStaysSend() {
        func mode(_ text: String, blocked: Bool = false, streaming: Bool = true) -> ComposerButtonMode {
            ChatComposerField(
                text: .constant(text), isStreaming: streaming,
                config: ChatComposerFieldConfig(placeholder: "", sendBlocked: blocked, sendPaused: true, sendWhileStreaming: true),
                onSend: {}, onStop: {}
            ).buttonMode
        }
        XCTAssertEqual(mode("hi"), .sendButton(active: false))
        XCTAssertEqual(mode(" "), .stopButton(active: true))
        XCTAssertEqual(mode("hi", blocked: true), .stopButton(active: true))
        XCTAssertEqual(mode("hi", streaming: false), .sendButton(active: false))
        XCTAssertFalse(ChatComposerFieldConfig(placeholder: "").sendPaused)
    }

    /// The phone's Tune sheet: a reply this device may not stop shows Send (off), never a dead Stop.
    func testStopOnlyWhenActiveShowsNoDeadStop() {
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: true, sendWhileStreaming: false, canSend: false, canStop: false,
                                                  stopOnlyWhenActive: true), .sendButton(active: false))
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: true, sendWhileStreaming: false, canSend: false, canStop: true,
                                                  stopOnlyWhenActive: true), .stopButton(active: true))
        XCTAssertFalse(ChatComposerFieldConfig(placeholder: "").stopOnlyWhenActive)
    }
}
