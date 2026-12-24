import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// A chat that went from the local model to a cloud one while a source is kept
/// on this Mac: the turns the local model answered may quote its raw text.
@MainActor
final class EmbeddedChatLocalTurnsTests: XCTestCase {
    private let ai = ScriptedAIService()
    private var provider = "ollama"
    private var localOnly = LocalOnlySettings(ticked: [.slack])

    private func makeEngine(_ store: MemoryEmbeddedChatStore) -> EmbeddedChatEngine {
        let spec = ChatSurfaceSpec(key: EmbeddedChatKey(contextType: "setup", contextID: "", conversationID: nil),
                                   persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false,
                                   systemPrompt: { "SYSTEM" }, emptyHint: "")
        return EmbeddedChatEngine(spec: spec, store: store, aiService: ai, gate: EmbeddedStreamGate(limit: 3),
                                  currentProvider: { self.provider }, localOnly: { self.localOnly })
    }

    private func send(_ text: String, to engine: EmbeddedChatEngine) async throws -> String {
        XCTAssertTrue(engine.send(text))
        await engine.finished()
        let call = ai.calls.count - 1
        let prompt = try XCTUnwrap(ai.calls.last).prompt
        ai.emit(.text("ok"), .turnComplete("ok"), .done, call: call)
        ai.finish(call: call)
        let idle = await waitForCondition { !engine.isStreaming }
        XCTAssertTrue(idle)
        return prompt
    }

    private func notices(_ store: MemoryEmbeddedChatStore) throws -> Int {
        try store.loadMessages().filter { $0.role == "system" && $0.text == EmbeddedChatReplay.localTurnsNotice }.count
    }

    func testACloudTurnReplaysNoLocalTurnAndSaysSoOnce() async throws {
        let store = MemoryEmbeddedChatStore()
        let engine = makeEngine(store)
        _ = try await send("LOCAL-QUESTION", to: engine)
        let local = try await send("another", to: engine)
        XCTAssertTrue(local.contains("LOCAL-QUESTION"), "the local model reads its own chat")

        provider = "claude"
        let first = try await send("cloud question", to: engine)
        XCTAssertFalse(first.contains("LOCAL-QUESTION"), first)
        XCTAssertEqual(try notices(store), 1)
        let second = try await send("next", to: engine)
        XCTAssertTrue(second.contains("cloud question"), second)
        XCTAssertFalse(second.contains("LOCAL-QUESTION"), second)
        XCTAssertEqual(try notices(store), 1, "said once per switch")
    }

    /// Once the switch was on, a config file that is missing or cut keeps the
    /// local model's turns out of the replay too.
    func testABadConfigFileKeepsTheTurnsOut() async throws {
        for (state, yaml) in LocalOnlyConfigFile.notAnAnswer {
            localOnly = try LocalOnlyConfigFile.with(LocalOnlyConfigFile.on("slack")) { path in
                _ = LocalOnlySettings.current()
                try LocalOnlyConfigFile.write(yaml, to: path)
                return .current()
            }
            provider = "ollama"
            let engine = makeEngine(MemoryEmbeddedChatStore())
            _ = try await send("LOCAL-QUESTION", to: engine)
            provider = "claude"
            let prompt = try await send("cloud question", to: engine)
            XCTAssertFalse(prompt.contains("LOCAL-QUESTION"), state)
        }
    }

    func testNothingTickedReplaysEverything() async throws {
        localOnly = .off
        let store = MemoryEmbeddedChatStore()
        let engine = makeEngine(store)
        _ = try await send("LOCAL-QUESTION", to: engine)
        provider = "claude"
        let prompt = try await send("cloud question", to: engine)
        XCTAssertTrue(prompt.contains("LOCAL-QUESTION"), prompt)
        XCTAssertEqual(try notices(store), 0)
    }

    func testOnlyTheQuestionALocalReplyAnswersGoesWithIt() {
        func row(_ id: Int64, _ role: String, provider: String? = nil) -> ChatMessageRecord {
            ChatMessageRecord(id: id, conversationID: 1, role: role, text: "\(id)", createdAt: 1, turnID: "t\(id)",
                              status: "complete", provider: provider)
        }
        let rows = [row(1, "user"), row(2, "user"), row(3, "system"), row(4, "assistant", provider: "ollama"),
                    row(5, "assistant", provider: "ollama"), row(6, "user"), row(7, "assistant", provider: "codex")]
        XCTAssertEqual(EmbeddedChatReplay.withoutLocalTurns(rows).map(\.id), [1, 3, 6, 7])
    }
}
