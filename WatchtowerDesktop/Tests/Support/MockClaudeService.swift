import Foundation
import WatchtowerCore

package final class MockClaudeService: AIServiceProtocol, @unchecked Sendable {
    private let events: [StreamEvent]
    private let eventSequence: [[StreamEvent]]
    private let error: (any Error)?
    private var hangs = false
    private var gated = false
    /// Streams parked on the release gate, finished by `release()`.
    private var _parked: [AsyncThrowingStream<StreamEvent, Error>.Continuation] = []
    private var _gateOpen = false
    private let lock = NSLock()
    private let signal = StateSignal()
    private var _callIndex = 0
    private var callIndex: Int {
        get { lock.withLock { _callIndex } }
        set { lock.withLock { _callIndex = newValue } }
    }
    private var _prompts: [String] = []
    /// Every prompt passed to `stream`, in call order.
    package var prompts: [String] { lock.withLock { _prompts } }
    private var _providers: [String?] = []
    /// Every provider passed to `stream`, in call order.
    package var providers: [String?] { lock.withLock { _providers } }
    private var _sessionIDs: [String?] = []
    /// Every sessionID passed to `stream`, in call order.
    package var sessionIDs: [String?] { lock.withLock { _sessionIDs } }
    private var _systemPrompts: [String?] = []
    /// Every systemPrompt passed to `stream`, in call order — nil on the turns
    /// that resume a session instead of opening one.
    package var systemPrompts: [String?] { lock.withLock { _systemPrompts } }
    private var _toolModes: [ChatToolMode?] = []
    /// Every toolMode passed to `stream`, in call order — nil on every
    /// draft-only surface (AGENT-04).
    package var toolModes: [ChatToolMode?] { lock.withLock { _toolModes } }

    package func withPrompt(elsewhere _: String) -> any AIServiceProtocol { self }

    package init(events: [StreamEvent] = [.text("Hello from Claude"), .done]) {
        self.events = events
        self.eventSequence = []
        self.error = nil
    }

    /// Create a mock that yields `events` and then leaves the stream OPEN
    /// forever — the consumer sees the events but the stream never finishes
    /// until the consuming task is cancelled. Simulates a run that is still
    /// mid-stream when something (a supersede, a user cancel) interrupts it.
    package init(events: [StreamEvent], thenHangs: Bool) {
        self.events = events
        self.eventSequence = []
        self.error = nil
        self.hangs = thenHangs
    }

    /// Create a mock that yields `events` and then holds the stream OPEN until
    /// `release()` is called — a run whose END the test controls, unlike
    /// `thenHangs`, which can only be ended by cancelling the consumer. Use it
    /// to hold one run mid-flight while asserting on what a second run is (not)
    /// doing, then let the first one finish normally.
    package init(events: [StreamEvent], thenAwaitsRelease: Bool) {
        self.events = events
        self.eventSequence = []
        self.error = nil
        self.gated = thenAwaitsRelease
    }

    /// Create a mock that yields `events` first, then fails the stream —
    /// simulates a mid-stream error after partial output.
    package init(events: [StreamEvent], thenError: any Error) {
        self.events = events
        self.eventSequence = []
        self.error = thenError
    }

    /// Create a mock that returns different events for each successive call.
    package init(eventSequence: [[StreamEvent]]) {
        self.events = []
        self.eventSequence = eventSequence
        self.error = nil
    }

    /// Create a mock that answers each call from `eventSequence` in turn, like
    /// `init(eventSequence:)`. A stream started before `release()` yields its
    /// events and then stays OPEN until `release()` finishes it; one started
    /// after `release()` finishes straight away. Use it to keep a first turn
    /// running for as long as the test needs it to.
    package init(eventSequence: [[StreamEvent]], thenAwaitsRelease: Bool) {
        self.events = []
        self.eventSequence = eventSequence
        self.error = nil
        self.gated = thenAwaitsRelease
    }

    package init(error: any Error) {
        self.events = []
        self.eventSequence = []
        self.error = error
    }

    /// Returns once at least `count` streams have been asked for — the mock's
    /// own signal, no clock.
    package func untilCalls(_ count: Int) async {
        await signal.until { [self] in prompts.count >= count }
    }

    /// Finish every stream parked on the release gate, and let any later stream
    /// run straight through.
    package func release() {
        let parked: [AsyncThrowingStream<StreamEvent, Error>.Continuation] = lock.withLock {
            _gateOpen = true
            let parked = _parked
            _parked = []
            return parked
        }
        for continuation in parked { continuation.finish() }
    }

    package func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        lock.withLock {
            _prompts.append(prompt)
            _providers.append(provider)
            _sessionIDs.append(sessionID)
            _systemPrompts.append(systemPrompt)
            _toolModes.append(toolMode)
        }
        signal.changed()
        let eventsToUse: [StreamEvent]
        if !eventSequence.isEmpty {
            let idx = callIndex
            callIndex += 1
            eventsToUse = idx < eventSequence.count ? eventSequence[idx] : eventSequence[eventSequence.count - 1]
        } else {
            eventsToUse = events
        }
        let error = self.error
        let hangs = self.hangs
        let gated = self.gated
        return AsyncThrowingStream { continuation in
            Task {
                for event in eventsToUse {
                    continuation.yield(event)
                }
                if hangs {
                    // Leave the stream open: the consumer's `for try await`
                    // only ends when its own task is cancelled.
                    return
                }
                if gated {
                    let alreadyOpen: Bool = self.lock.withLock {
                        if self._gateOpen { return true }
                        self._parked.append(continuation)
                        return false
                    }
                    // Park: `release()` owns this continuation from here on.
                    if !alreadyOpen { return }
                }
                if let error {
                    continuation.finish(throwing: error)
                } else {
                    continuation.finish()
                }
            }
        }
    }

    /// A database chat's turn (`ai query --persist`): the scripted events
    /// with the run's writes (`FakeEmbeddedPersist.wrap`).
    package func stream( // swiftlint:disable:this function_parameter_count
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?,
        persist: ChatQueryPersist
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        FakeEmbeddedPersist.wrap({ [self] in
            stream(prompt: prompt, systemPrompt: systemPrompt, sessionID: nil, dbPath: dbPath, model: model,
                   provider: provider, toolMode: toolMode, readFolder: readFolder, ownerInstructions: ownerInstructions,
                   purpose: purpose, readFolderAskID: readFolderAskID, readFolderRoundID: readFolderRoundID)
        }, dbPath: dbPath, persist: persist, provider: provider)
    }
}
