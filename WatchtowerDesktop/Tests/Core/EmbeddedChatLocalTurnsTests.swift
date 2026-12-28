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
    private var catalog = AIModelCatalog(providers: ProviderCatalogFixture.providers())

    private func makeEngine(_ store: MemoryEmbeddedChatStore) -> EmbeddedChatEngine {
        let spec = ChatSurfaceSpec(key: EmbeddedChatKey(contextType: "setup", contextID: "", conversationID: nil),
                                   persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false,
                                   systemPrompt: { "SYSTEM" }, catalog: catalog, emptyHint: "")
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

    /// A local server can serve a cloud model, and only the CLI can tell: a turn
    /// on one carries a second prompt without the local model's turns.
    func testATurnOnALocalServerCarriesAPromptForAModelElsewhere() async throws {
        let store = MemoryEmbeddedChatStore()
        let engine = makeEngine(store)
        _ = try await send("LOCAL-QUESTION", to: engine)
        XCTAssertNil(ai.calls.last?.promptElsewhere, "nothing to leave out yet")
        provider = "claude"
        _ = try await send("CLOUD-QUESTION", to: engine)
        XCTAssertNil(ai.calls.last?.promptElsewhere, "the one prompt already leaves them out")

        provider = "ollama"
        let whole = try await send("next", to: engine)
        XCTAssertTrue(whole.contains("LOCAL-QUESTION"), whole)
        let elsewhere = try XCTUnwrap(ai.calls.last?.promptElsewhere)
        XCTAssertFalse(elsewhere.contains("LOCAL-QUESTION"), elsewhere)
        XCTAssertTrue(elsewhere.contains("CLOUD-QUESTION"), elsewhere)
        XCTAssertTrue(elsewhere.hasSuffix("next"), elsewhere)

        localOnly = .off
        _ = try await send("last", to: engine)
        XCTAssertNil(ai.calls.last?.promptElsewhere, "nothing is ticked: one prompt, as before")
    }

    /// The prompt a CLI sends by default is the one that leaves the turns out.
    func testTheCLIIsHandedTheWholePromptApart() throws {
        let payload = WatchtowerAIService.stdinPayload(prompt: "WHOLE", systemPrompt: nil, promptElsewhere: "WITHOUT")
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: payload) as? [String: String])
        XCTAssertEqual(object, ["prompt": "WITHOUT", "local_prompt": "WHOLE"])
        let service = try XCTUnwrap(WatchtowerAIService().withPrompt(elsewhere: "WITHOUT") as? WatchtowerAIService)
        XCTAssertEqual(service.promptElsewhere, "WITHOUT")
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
        XCTAssertEqual(EmbeddedChatReplay.withoutLocalTurns(rows, isLocal: catalog.mayBeLocalAnswer).map(\.id), [1, 3, 6, 7])
    }

    /// Before the catalog is read nothing says which answers were local: none
    /// goes to the cloud. Once it is read, the cloud ones are back.
    func testACatalogNotReadYetSendsNoAnswerToTheCloud() async throws {
        catalog = AIModelCatalog(providers: [])
        let engine = makeEngine(MemoryEmbeddedChatStore())
        _ = try await send("LOCAL-QUESTION", to: engine)
        provider = "claude"
        _ = try await send("CLOUD-QUESTION", to: engine)
        let unread = try await send("next", to: engine)
        XCTAssertFalse(unread.contains("LOCAL-QUESTION"), unread)
        XCTAssertFalse(unread.contains("CLOUD-QUESTION"), unread)

        catalog.replaceProviders(ProviderCatalogFixture.providers())
        let read = try await send("last", to: engine)
        XCTAssertFalse(read.contains("LOCAL-QUESTION"), read)
        XCTAssertTrue(read.contains("CLOUD-QUESTION"), read)
    }

    /// The launch read is still running when the owner sends: the turn waits
    /// for it, so a cloud chat keeps its history.
    func testATurnWaitsForTheCatalogBeingRead() async throws {
        let rows = ProviderCatalogFixture.providers()
        catalog = AIModelCatalog(providers: rows)
        let store = MemoryEmbeddedChatStore()
        provider = "claude"
        _ = try await send("CLOUD-QUESTION", to: makeEngine(store))

        let (gate, open) = AsyncStream.makeStream(of: Void.self)
        catalog = AIModelCatalog {
            for await _ in gate {}
            return nil
        }
        let reading = Task { [catalog] in await catalog.load() }
        let started = await waitForCondition { self.catalog.isLoading }
        XCTAssertTrue(started)
        let engine = makeEngine(store)
        XCTAssertTrue(engine.send("next"))
        for _ in 0..<20 { await Task.yield() }
        XCTAssertEqual(ai.calls.count, 1, "nothing is sent while the catalog is read")

        catalog.replaceProviders(rows)
        open.finish()
        await reading.value
        await engine.finished()
        let prompt = try XCTUnwrap(ai.calls.last).prompt
        XCTAssertEqual(ai.calls.count, 2)
        XCTAssertTrue(prompt.contains("CLOUD-QUESTION"), prompt)
        ai.finish(call: 1)
    }

    /// An answer of a provider the catalog does not know counts as local; one
    /// that names no provider ran on the default one.
    func testAnUnknownProvidersAnswerStaysHere() async throws {
        let engine = makeEngine(MemoryEmbeddedChatStore())
        provider = "acme"
        _ = try await send("UNKNOWN-QUESTION", to: engine)
        provider = "claude"
        let prompt = try await send("cloud question", to: engine)
        XCTAssertFalse(prompt.contains("UNKNOWN-QUESTION"), prompt)

        XCTAssertTrue(catalog.mayBeLocalAnswer("acme"))
        XCTAssertTrue(catalog.mayBeLocalAnswer("ollama"))
        XCTAssertFalse(catalog.mayBeLocalAnswer("codex"))
        XCTAssertFalse(catalog.mayBeLocalAnswer(nil))
        XCTAssertFalse(catalog.mayBeLocalAnswer(""))
    }
}
