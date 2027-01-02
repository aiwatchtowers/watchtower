import SwiftUI
import ViewInspector
import XCTest
@testable import ChatUI
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// What an embedded chat's screen does with the engine's queue of messages sent while a turn runs.
@MainActor
final class EmbeddedChatQueueViewTests: XCTestCase {
    private var ai: ScriptedAIService!

    override func setUp() {
        ai = ScriptedAIService()
    }

    private func engine(
        store: MemoryEmbeddedChatStore? = nil,
        branches: Bool = false,
        prompts: [ChatStarterPrompt] = [],
        gate: EmbeddedStreamGate? = nil,
        filesNeedText: Bool = true,
        holdsTurns: @escaping @MainActor () -> Bool = { false }
    ) -> EmbeddedChatEngine {
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "test", contextID: UUID().uuidString, conversationID: nil),
            persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false, systemPrompt: { "S" },
            // A chat branches only when it composes (`ChatSurfaceSpec.branches`).
            compose: branches ? "watchman_goal" : nil, holdsTurns: holdsTurns, emptyHint: "Ask about this",
            starterPrompts: prompts, filesNeedText: filesNeedText, branches: branches)
        return EmbeddedChatEngine(
            spec: spec, store: store ?? MemoryEmbeddedChatStore(), aiService: ai,
            gate: gate ?? EmbeddedStreamGate(limit: 3))
    }

    /// A turn that streams until the test ends it.
    private func busyEngine() async -> EmbeddedChatEngine {
        let engine = engine()
        engine.send("first")
        await engine.finished()
        return engine
    }

    private func type(_ text: String, into engine: EmbeddedChatEngine) {
        engine.draft = text
        XCTAssertTrue(engine.sendDraft(), "the engine took \(text)")
    }

    /// Idle, not held, with a message waiting: what a lost turn lock leaves until the surface's next look.
    private func leaveWaitingIdle(_ text: String, on engine: EmbeddedChatEngine) {
        engine.setTurnHeldElsewhere(true)
        type(text, into: engine)
        engine.setTurnHeldElsewhere(false, drains: false)
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(engine.waiting.map(\.typed), [text])
    }

    private func composer(_ engine: EmbeddedChatEngine) -> EmbeddedChatComposer {
        EmbeddedChatComposer(engine: engine, placeholder: "Ask")
    }

    private func field(_ engine: EmbeddedChatEngine) throws -> ChatComposerField {
        try composer(engine).inspect().find(ChatComposerField.self).actualView()
    }

    /// A row action, drawn as a titled button or as an icon one that carries the title as its label.
    private func has(_ label: String, in view: InspectableView<ViewType.ClassifiedView>) -> Bool {
        (try? view.find(ViewType.Button.self) {
            (try? $0.accessibilityLabel().string()) == label
                || (try? $0.labelView().find(ViewType.Text.self).string()) == label
        }) != nil
    }

    func testSendWorksWhileTheAssistantAnswers() async throws {
        let engine = await busyEngine()
        engine.draft = "next"
        let field = try field(engine)
        XCTAssertEqual(field.buttonMode, .sendButton(active: true))
        field.onSend()
        XCTAssertEqual(engine.waiting.map(\.typed), ["next"])
        XCTAssertEqual(engine.draft, "")
        XCTAssertEqual(ai.calls.count, 1, "it waits for the running turn")
    }

    func testSendWorksWhileAnotherDeviceHoldsTheTurn() throws {
        let engine = engine()
        engine.setTurnHeldElsewhere(true)
        engine.draft = "next"
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: true))
    }

    func testTheQueueShowsWithEditAndRemove() async throws {
        let engine = await busyEngine()
        XCTAssertThrowsError(try composer(engine).inspect().find(QueuedMessagesView.self), "nothing waits yet")
        type("second", into: engine)
        type("third", into: engine)
        let view = try composer(engine).inspect()
        XCTAssertNoThrow(try view.find(text: "second"))
        XCTAssertNoThrow(try view.find(text: "third"))
        XCTAssertNoThrow(try view.find(text: ChatComposerModel.queuedCaption))

        try view.find(button: ChatComposerModel.editQueuedLabel).tap()
        XCTAssertEqual(engine.draft, "second")
        XCTAssertEqual(engine.waiting.map(\.typed), ["third"])

        let after = try composer(engine).inspect()
        let remove = try after.find(ViewType.Button.self) {
            (try? $0.accessibilityLabel().string()) == ChatComposerModel.removeQueuedLabel
        }
        try remove.tap()
        XCTAssertTrue(engine.waiting.isEmpty)
        XCTAssertEqual(engine.draft, "second", "Remove leaves the field alone")
    }

    func testSendIsOffInAnEditDuringATurn() async throws {
        let store = MemoryEmbeddedChatStore()
        let messageID = try await store.append(role: "user", text: "old words")
        let engine = engine(store: store, branches: true)
        engine.refresh()
        engine.beginEditing(messageID: messageID)
        XCTAssertEqual(engine.editing, messageID)
        XCTAssertEqual(engine.draft, "old words")
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: true), "an edit of an idle chat sends")

        engine.setTurnHeldElsewhere(true)
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: false), "held elsewhere")

        engine.setTurnHeldElsewhere(false)
        // A card's answer starts a turn while the edit stays open.
        engine.send("answer")
        await engine.finished()
        let field = try field(engine)
        XCTAssertFalse(ChatComposerField.canSend(text: field.text, hasAttachments: false, config: field.config))
        XCTAssertEqual(field.buttonMode, .stopButton(active: true))
    }

    func testStopShowsWithAnEmptyField() async throws {
        let busy = await busyEngine()
        XCTAssertEqual(try field(busy).buttonMode, .stopButton(active: true))

        let engine = engine()
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: false))
        leaveWaitingIdle("waits", on: engine)
        let field = try field(engine)
        XCTAssertEqual(field.buttonMode, .stopButton(active: true), "Stop returns what waits")
        try XCTUnwrap(field.onStop)()
        XCTAssertEqual(engine.draft, "waits")
        XCTAssertTrue(engine.waiting.isEmpty)

        engine.draft = ""
        leaveWaitingIdle("by Esc", on: engine)
        try XCTUnwrap(try self.field(engine).onEscape)()
        XCTAssertEqual(engine.draft, "by Esc")
        XCTAssertTrue(engine.waiting.isEmpty)
    }

    // MARK: - Stop on a surface with its own Esc

    private func composerWithOwnEsc(_ engine: EmbeddedChatEngine, hidesError: Bool = false) -> EmbeddedChatComposer {
        EmbeddedChatComposer(engine: engine, placeholder: "Ask", onEscape: {}, hidesError: hidesError)
    }

    func testAFilledFieldKeepsAStopWhereEscIsTheSurfaces() async throws {
        let engine = await busyEngine()
        engine.draft = "half a thought"
        XCTAssertThrowsError(try composer(engine).inspect().find(button: "Stop"), "Esc stops here")
        for hidesError in [false, true] {
            XCTAssertNoThrow(try composerWithOwnEsc(engine, hidesError: hidesError).inspect().find(button: "Stop"))
        }
        let view = try composerWithOwnEsc(engine).inspect()
        XCTAssertEqual(try view.find(ChatComposerField.self).actualView().buttonMode, .sendButton(active: true))

        try view.find(button: "Stop").tap()
        await engine.finished()
        XCTAssertFalse(engine.isBusy)
        XCTAssertEqual(engine.messages.last?.message.status, "partial")
        XCTAssertEqual(engine.draft, "half a thought", "the field is left alone")
        XCTAssertThrowsError(try composerWithOwnEsc(engine).inspect().find(button: "Stop"), "nothing runs")
    }

    /// One Stop at a time: with nothing to send the round button is it. The small one keeps its line, so the composer
    /// does not move at the first typed letter.
    func testTheSmallStopWaitsForTheRoundButtonToBecomeSend() async throws {
        let engine = await busyEngine()
        for (draft, round, shows) in [
            ("", ComposerButtonMode.stopButton(active: true), false),
            ("half a thought", .sendButton(active: true), true)
        ] {
            engine.draft = draft
            for hidesError in [false, true] {
                let view = try composerWithOwnEsc(engine, hidesError: hidesError).inspect()
                XCTAssertEqual(try view.find(ChatComposerField.self).actualView().buttonMode, round)
                let small = try view.find(button: "Stop")
                XCTAssertEqual(try small.opacity(), shows ? 1 : 0, draft)
                XCTAssertEqual(small.isDisabled(), !shows, draft)
                XCTAssertEqual(try small.accessibilityHidden(), !shows, draft)
            }
        }
    }

    // MARK: - A slot wait and files

    func testASlotWaitOffersCancelAndStop() async throws {
        let gate = EmbeddedStreamGate(limit: 1)
        let other = engine(gate: gate)
        other.send("first")
        await other.finished()
        let engine = engine(gate: gate)
        engine.send("mine")
        XCTAssertTrue(engine.isQueued)
        XCTAssertEqual(try field(engine).buttonMode, .stopButton(active: true))
        let view = try composerWithOwnEsc(engine).inspect()
        XCTAssertNoThrow(try view.find(button: "Cancel"))
        XCTAssertThrowsError(try view.find(button: "Stop"), "Cancel is that Stop")
        engine.draft = "next"
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: true))
        try XCTUnwrap(try field(engine).onStop)()
        XCTAssertEqual(engine.draft, "mine\nnext")
    }

    private func fileTray(_ client: RecordingChatClient) -> ChatAttachmentTray {
        client.answer = { op in
            guard case .attach = op else { return nil }
            return .applied(.attachment(id: 31))
        }
        return ChatAttachmentTray(client: client, conversationID: 1)
    }

    func testSendStaysSendWhileAFileAttaches() async throws {
        let engine = await busyEngine()
        let client = RecordingChatClient()
        let (release, go) = AsyncStream.makeStream(of: Void.self)
        client.beforeAnswer = { _ in for await _ in release { return } }
        let tray = fileTray(client)
        engine.attachmentTray = tray
        engine.draft = "with the plan"
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: true))

        let attaching = Task { await tray.attach(.path("/tmp/acme-plan.png")) }
        await client.sent(1) { if case .attach = $0 { true } else { false } }
        XCTAssertTrue(tray.isBusy)
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: false), "no Stop under the pointer")
        engine.draft = ""
        XCTAssertEqual(try field(engine).buttonMode, .stopButton(active: true))
        engine.draft = "with the plan"
        go.yield()
        await attaching.value
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: true))
    }

    func testSendStaysSendWhileTheSurfaceHoldsItsTurns() async throws {
        var holds = false
        let engine = engine { holds }
        engine.send("first")
        await engine.finished()
        engine.draft = "next"
        holds = true
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: false))
        engine.draft = ""
        XCTAssertEqual(try field(engine).buttonMode, .stopButton(active: true))
    }

    /// The file of a message that waits for its slot stays in the tray till it starts: it is no content of the next one.
    func testAClaimedFileIsNothingToSend() async throws {
        let gate = EmbeddedStreamGate(limit: 1)
        let other = engine(gate: gate)
        other.send("first")
        await other.finished()
        let engine = engine(gate: gate, filesNeedText: false)
        let tray = fileTray(RecordingChatClient())
        engine.attachmentTray = tray
        await tray.attach(.path("/tmp/acme-plan.png"))
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: true), "a file alone is a message here")

        XCTAssertTrue(engine.sendDraft())
        XCTAssertTrue(engine.isQueued)
        XCTAssertEqual(tray.attachments.map(\.id), [31])
        XCTAssertEqual(try field(engine).buttonMode, .stopButton(active: true))
        engine.stop()
        XCTAssertEqual(try field(engine).buttonMode, .sendButton(active: true), "its file is the field's again")
    }

    func testActionsAreOffWhileMessagesWaitOnAnIdleEngine() async throws {
        let store = MemoryEmbeddedChatStore()
        let engine = engine(store: store, branches: true)
        engine.send("question")
        await engine.finished()
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        let done = await waitForCondition { !engine.isStreaming }
        XCTAssertTrue(done)
        let replyID = try XCTUnwrap(engine.messages.last?.id)
        let feed = { EmbeddedChatFeed(engine: engine, density: .compact, accessory: { _ in EmptyView() }, openArtifact: { _ in }) }
        XCTAssertTrue(EmbeddedChatFeed<EmptyView>.retryEnabled(engine: engine, messageID: replyID, lastAssistantID: replyID))
        let before = try EmbeddedChatRows(engine: engine).inspect()
        XCTAssertTrue(has("Retry", in: before))
        XCTAssertTrue(has(ChatMessageRow.editLabel, in: before))
        XCTAssertTrue(has(ChatMessageRow.regenerateLabel, in: before))
        XCTAssertTrue(engine.allowsHandOff)

        leaveWaitingIdle("waits", on: engine)
        XCTAssertFalse(EmbeddedChatFeed<EmptyView>.retryEnabled(engine: engine, messageID: replyID, lastAssistantID: replyID))
        XCTAssertFalse(engine.allowsHandOff, "Hand to Claude would leave the queued messages behind")
        let context = feed().context(follows: false)
        XCTAssertTrue(context.locksControls, "Edit, Regenerate and the version switcher follow this")
        XCTAssertFalse(context.isTurnRunning, "nothing runs, so nothing says it thinks")
        let rows = try EmbeddedChatRows(engine: engine).inspect()
        XCTAssertFalse(has("Retry", in: rows))
        XCTAssertFalse(has(ChatMessageRow.editLabel, in: rows))
        XCTAssertFalse(has(ChatMessageRow.regenerateLabel, in: rows))
    }

    func testTheStarterPromptsGoWhileAMessageWaits() throws {
        let prompt = ChatStarterPrompt(title: "What was decided?", text: "What was decided?", sendsImmediately: true)
        let engine = engine(prompts: [prompt])
        XCTAssertNoThrow(try EmbeddedChatRows(engine: engine).inspect().find(button: prompt.title))
        leaveWaitingIdle("waits", on: engine)
        XCTAssertThrowsError(try EmbeddedChatRows(engine: engine).inspect().find(button: prompt.title))
    }

    func testACardsAnswerIsNotRefusedInSilenceWhileMessagesWait() async throws {
        let store = MemoryEmbeddedChatStore()
        _ = try await store.append(role: "user", text: "Plan it")
        _ = try await store.append(role: "assistant", text: """
        ```watchtower-question
        {"questions":[{"id":"q","question":"Ship it?","options":[{"label":"Yes"},{"label":"No"}]}]}
        ```
        """)
        let engine = engine(store: store)
        XCTAssertNoThrow(try EmbeddedChatRows(engine: engine).inspect().find(button: QuestionPartView.sendLabel))

        leaveWaitingIdle("waits", on: engine)
        let card = try EmbeddedChatRows(engine: engine).inspect().find(QuestionPartView.self)
        XCTAssertThrowsError(try card.find(button: QuestionPartView.sendLabel), "no button whose press is dropped")
        XCTAssertTrue(try card.find(ViewType.Button.self).isDisabled(), "the options read as off")
    }
}
