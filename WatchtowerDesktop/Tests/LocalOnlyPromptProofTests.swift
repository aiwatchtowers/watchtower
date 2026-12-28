import GRDB
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The app's half of the proof of LOCAL-01 (Go: cmd/local_only_proof_test.go):
/// no raw text of a source ticked in On This Mac Only gets into a prompt the
/// app itself puts together. Every text here is built the way the app builds
/// it, with the setting read from a config file, and each place that holds raw
/// text has a marker of its own.
///
/// The app never asks whether the local server runs: what it leaves out depends
/// on the setting alone, so a stopped server has no run of its own. In its place
/// each path runs with a config file caught while something writes it.
@MainActor
final class LocalOnlyPromptProofTests: XCTestCase {
    private typealias Source = LocalOnlySettings.Source

    /// Raw text of `sources`: ticking any one of them must hide it.
    private struct Marker {
        let text: String
        let sources: [Source]

        init(_ text: String, _ sources: Source...) {
            self.text = text
            self.sources = sources.isEmpty ? Source.allCases : sources
        }
    }

    private struct Path {
        let name: String
        let markers: [Marker]
        /// Everything the cloud model is given.
        let sent: (LocalOnlyPromptProofTests) async throws -> String
    }

    private var manager: DatabaseManager!
    private var dbPath: String!

    private var pool: DatabasePool { manager.dbPool }

    override func setUp() async throws {
        (manager, dbPath) = try TestDatabase.createDatabaseManager()
    }

    override func tearDown() async throws {
        TestDatabase.cleanup(path: dbPath)
    }

    // MARK: - The table

    private static let paths: [Path] = [
        Path(name: "meeting chat", markers: [Marker("MARK-transcript", .meetings)]) { try await $0.meetingChat() },
        Path(name: "idea chat", markers: quotes) { test in
            let (idea, mentions) = try test.idea()
            let conversation = try await IdeaChatSurface.conversationID(for: idea, dbPool: test.pool)
            return try await test.turn(IdeaChatSurface.spec(idea: idea, mentions: mentions, conversationID: conversation,
                                                            dbPool: test.pool))
        },
        Path(name: "Inbox idea handed on", markers: quotes) { test in
            let (idea, mentions) = try test.idea()
            return test.handedOn(InboxCardSubject(idea: idea, mentions: mentions))
        },
        Path(name: "Inbox message", markers: [Marker("MARK-message", .slack)]) { test in
            test.handedOn(test.message(trigger: "mention", snippet: "MARK-message", place: "#backend"))
        },
        Path(name: "Inbox mail", markers: [Marker("MARK-mail", .email), Marker("MARK-subject", .email)]) { test in
            test.handedOn(test.message(trigger: "email_received", snippet: "MARK-subject — MARK-mail", place: "MARK-subject"))
        },
        Path(name: "automation card", markers: [Marker("MARK-cardtitle"), Marker("MARK-cardbody")]) { test in
            let card = AutomationOutputCard(id: 5, automationID: 1, automationName: "Roundup", runID: 42, title: "MARK-cardtitle",
                                            body: "MARK-cardbody", priority: "medium", createdAt: Date(), link: "")
            let attached = AppState.inboxChatAttachment(InboxCardSubject(card), outputs: [card])
            return [test.handedOn(InboxCardSubject(card)), attached.name, attached.markdown, InboxCardTexts.discussMessage(card),
                    InboxCardTexts.handToAgentTask(card), InboxCardTexts.agentActionTask(card, task: "Look into it")]
                .joined(separator: "\n")
        },
        Path(name: "Discuss on a card of the list", markers: [Marker("MARK-listtitle"), Marker("MARK-preview")]) { test in
            var card = try InboxListFeeds.artifact("o12", title: "MARK-listtitle")
            card.preview = "MARK-preview"
            let entry = try XCTUnwrap(InboxListModel(
                feed: InboxListFeeds.feed(cards: [card]), filter: .all, platform: .mac, hidden: InboxHiddenRows(),
                now: InboxListFeeds.now).groups.flatMap(\.entries).first)
            guard case let .chat(subject, message) = InboxRowActions.discuss(card, entry: entry) else {
                XCTFail("Discuss opens a chat")
                return ""
            }
            return test.handedOn(subject) + message
        },
        Path(name: "a chat the local model answered", markers: [Marker("MARK-localreply")]) { try await $0.replay() },
        Path(name: "task made of a briefing item", markers: [Marker("MARK-snippet", .slack)]) {
            try await $0.briefingTask(trigger: "mention", snippet: "MARK-snippet")
        },
        Path(name: "task made of a briefing item on a mail",
             markers: [Marker("MARK-mail", .email), Marker("MARK-subject", .email)]) {
            try await $0.briefingTask(trigger: "email_received", snippet: "MARK-subject — MARK-mail")
        }
    ]

    private static let quotes = [
        Marker("MARK-slackquote", .slack), Marker("MARK-gmailquote", .email), Marker("MARK-imapquote", .email),
        Marker("MARK-meetingquote", .meetings), Marker("MARK-chatquote")
    ]

    // MARK: - The three runs

    func testNothingTickedShowsEveryMarker() async throws {
        for path in Self.paths {
            let sent = try await run(path, "ai:\n  provider: claude\n")
            for marker in path.markers {
                XCTAssertTrue(sent.contains(marker.text), "\(path.name) proves nothing about \(marker.text)")
            }
        }
    }

    func testATickedSourceLeavesNoMarker() async throws {
        for path in Self.paths {
            for source in Source.allCases {
                let sent = try await run(path, LocalOnlyConfigFile.on(source.rawValue))
                XCTAssertFalse(sent.isEmpty, path.name)
                for marker in path.markers {
                    XCTAssertEqual(sent.contains(marker.text), !marker.sources.contains(source),
                                   "\(path.name), \(source.name) ticked: \(marker.text)")
                }
            }
        }
    }

    /// The setting was on, then the file is cut: everything stays here.
    func testACutConfigFileLeavesNoMarker() async throws {
        for path in Self.paths {
            let sent = try await run(path, LocalOnlyConfigFile.on("slack, email, meetings"), then: "ai:\n")
            for marker in path.markers {
                XCTAssertFalse(sent.contains(marker.text), "\(path.name): \(marker.text)")
            }
        }
    }

    // MARK: - The runs again, with sending allowed

    /// The owner's leave to send while the local model is missing is for calls
    /// Go's guard makes. What the app puts together still holds no raw text.
    func testATickedSourceLeavesNoMarkerWithSendingAllowed() async throws {
        for path in Self.paths {
            for source in Source.allCases {
                let sent = try await run(path, Self.on(source.rawValue, whenUnavailable: "cloud"))
                XCTAssertFalse(sent.isEmpty, path.name)
                for marker in path.markers {
                    XCTAssertEqual(sent.contains(marker.text), !marker.sources.contains(source),
                                   "\(path.name), \(source.name) ticked, cloud saved: \(marker.text)")
                }
            }
        }
    }

    func testACutConfigFileLeavesNoMarkerWithSendingAllowed() async throws {
        for path in Self.paths {
            let sent = try await run(path, Self.on("slack, email, meetings", whenUnavailable: "cloud"), then: "ai:\n")
            for marker in path.markers {
                XCTAssertFalse(sent.contains(marker.text), "\(path.name), cloud was saved: \(marker.text)")
            }
        }
    }

    /// The reader takes the file whatever the key says, as Go does, and hides
    /// just what is ticked.
    func testNoWordOfTheChoiceUnticksASource() throws {
        for word in ["cloud", "wait", "Cloud", "later", "clo", "\"\"", "", "true", "[cloud]", "{cloud: true}"] {
            for source in Source.allCases {
                try LocalOnlyConfigFile.with(Self.on(source.rawValue, whenUnavailable: word)) { _ in
                    XCTAssertEqual(LocalOnlySettings.current().ticked, [source], "when_unavailable: \(word)")
                }
            }
        }
    }

    private static func on(_ sources: String, whenUnavailable word: String) -> String {
        LocalOnlyConfigFile.on(sources) + "    when_unavailable: \(word)\n"
    }

    // MARK: - Nothing is missing

    /// The files that build a chat of the app or start a turn, and what covers
    /// each. A new one fails until it is here.
    func testEveryPromptBuilderIsAccountedFor() throws {
        let accounted = [
            "MeetingChatSurface.swift": "in the table",
            "IdeaChatSurface.swift": "in the table",
            "InboxCardTexts.swift": "in the table: every Inbox hand-on",
            "InboxWaitingRow.swift": "in the table: Discuss on a card of the list",
            "TargetChatViewModel.swift": "in the table: the task's own text; its tracks and labels are processed text",
            "EmbeddedChatEngine.swift": "in the table: the replay",
            // Views that hand an InboxCardSubject to InboxCardTexts.
            "InboxDayPane.swift": "a briefing and a day plan: processed text",
            "InboxCardButtons.swift": "the automation card, by InboxCardTexts",
            "InboxRefHooks.swift": "the Inbox message, by InboxCardTexts",
            "InboxArtifactCard.swift": "the automation card, by InboxCardTexts",
            "InboxCardPress.swift": "the automation card, by InboxCardTexts",
            "InboxMessagePane.swift": "the Inbox message, by InboxCardTexts",
            "TrackDetailView.swift": "a track and its events: processed text",
            // Chats whose prompt holds none of the three sources.
            "TrackChatSurface.swift": "the track's own fields: processed text",
            "InboxTuningChatSurface.swift": "Go composes the prompt (cmd/local_only_proof_chats_test.go)",
            "WatchmanChat.swift": "Go composes the prompt (cmd/local_only_proof_chats_test.go)",
            "AutomationEditorChatSurface.swift": "a recipe, its draft and the shipped prompts",
            "SpecReviewThreadSurface.swift": "a document of a repository and the review of it",
            "CodeQuestionSurface.swift": "code",
            "ReviewerSurface.swift": "a diff",
            "AskExplainSurface.swift": "an agent's question to the owner",
            "SessionDecisionDiscussSurface.swift": "a decision of an agent session",
            "SetupAssistantChat.swift": "the setup of an account; its screen, no message",
            "ConnectAssistantSession.swift": "the setup of an account; its screen, no message",
            "ConnectBrowserProbe.swift": "a fixed prompt"
        ]
        let package = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let sources = package.appendingPathComponent("Sources")
        let found = try XCTUnwrap(FileManager.default.enumerator(at: sources, includingPropertiesForKeys: nil))
        let builders = try found.compactMap { $0 as? URL }.filter { $0.pathExtension == "swift" }.filter { file in
            let text = try String(contentsOf: file, encoding: .utf8)
            return ["ChatSurfaceSpec(", "aiService.stream(", "InboxCardSubject("].contains(where: text.contains)
        }
        XCTAssertEqual(Set(builders.map(\.lastPathComponent)), Set(accounted.keys))
    }

    // MARK: - Running a path

    private func run(_ path: Path, _ yaml: String, then cut: String? = nil) async throws -> String {
        try await setUpAnew()
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("local-only-proof-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let config = dir.appendingPathComponent("config.yaml").path
        try LocalOnlyConfigFile.write(yaml, to: config)
        return try await LocalOnlySettings.$testConfigPath.withValue(config) {
            if let cut {
                XCTAssertEqual(LocalOnlySettings.current(), .everything)
                try LocalOnlyConfigFile.write(cut, to: config)
            }
            return try await path.sent(self)
        }
    }

    private func setUpAnew() async throws {
        TestDatabase.cleanup(path: dbPath)
        (manager, dbPath) = try TestDatabase.createDatabaseManager()
    }

    /// What the provider of a chat gets for one owner turn.
    private func turn(_ spec: ChatSurfaceSpec) async throws -> String {
        let ai = ScriptedAIService()
        let engine = makeSurfaceEngine(spec, dbPool: pool, ai: ai)
        return try await turn(engine, ai)
    }

    private func turn(_ engine: EmbeddedChatEngine, _ ai: ScriptedAIService, answer: String = "ok") async throws -> String {
        XCTAssertTrue(engine.send("What is this about?"))
        await engine.finished()
        let call = try XCTUnwrap(ai.calls.last)
        ai.emit(.text(answer), .turnComplete(answer), .done, call: ai.calls.count - 1)
        ai.finish(call: ai.calls.count - 1)
        let idle = await waitForCondition { !engine.isStreaming }
        XCTAssertTrue(idle)
        return [call.prompt, call.systemPrompt ?? ""].joined(separator: "\n")
    }

    /// Every text a press on an Inbox card hands to a chat or an agent.
    private func handedOn(_ subject: InboxCardSubject) -> String {
        let attached = AppState.inboxChatAttachment(subject, outputs: [])
        return [attached.name, attached.markdown, InboxCardTexts.discussMessage(subject), InboxCardTexts.handToAgentTask(subject)]
            .joined(separator: "\n")
    }

    // MARK: - Samples

    private func meetingChat() async throws -> String {
        let row = try await pool.write { db in
            try TestDatabase.insertMeetingTranscript(db, id: 7, title: "Weekly sync", transcriptText: "MARK-transcript")
            return try MeetingTranscriptQueries.fetch(db, id: 7)
        }
        let conversation = try await MeetingChatSurface.conversationID(transcriptID: 7, title: "Weekly sync", dbPool: pool)
        let spec = try XCTUnwrap(MeetingChatSurface.spec(
            transcript: XCTUnwrap(row), transcriptID: 7, recapContent: nil, conversationID: conversation, dbPool: pool))
        return try await turn(spec)
    }

    private func idea() throws -> (Idea, [IdeaMention]) {
        try pool.write { db in
            let id = try TestDatabase.insertIdea(db, title: "Move the queue", essence: "Fewer retries")
            for source in ["slack", "gmail", "imap", "meeting", "chat"] {
                try TestDatabase.insertIdeaMention(db, ideaID: id, source: source, ref: "ref-\(source)",
                                                   quote: "MARK-\(source)quote", author: "Ann", saidAt: "2026-10-01T10:00:00Z")
            }
            let idea = try XCTUnwrap(Idea.fetchOne(db, sql: "SELECT * FROM ideas WHERE id = ?", arguments: [id]))
            let mentions = try IdeaMention.fetchAll(db, sql: "SELECT * FROM idea_mentions WHERE idea_id = ?", arguments: [id])
            return (idea, mentions)
        }
    }

    private func message(trigger: String, snippet: String, place: String) -> InboxCardSubject {
        let item = InboxItem(row: Row(["id": 9, "trigger_type": trigger, "snippet": snippet]
            as [String: (any DatabaseValueConvertible)?]))
        return InboxCardSubject(message: HomeFeedInboxRow(item: item, stamp: Date(), who: "Ann", whereText: place))
    }

    /// The second turn of a chat whose first the local model answered.
    private func replay() async throws -> String {
        let ai = ScriptedAIService()
        var provider = "ollama"
        let spec = ChatSurfaceSpec(key: EmbeddedChatKey(contextType: "setup", contextID: "", conversationID: nil),
                                   persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false,
                                   systemPrompt: { "SYSTEM" }, catalog: AIModelCatalog(providers: ProviderCatalogFixture.providers()),
                                   emptyHint: "")
        let engine = EmbeddedChatEngine(
            spec: spec, store: MemoryEmbeddedChatStore(), aiService: ai, gate: EmbeddedStreamGate()
        ) { provider }
        _ = try await turn(engine, ai, answer: "MARK-localreply")
        provider = "claude"
        return try await turn(engine, ai)
    }

    /// The chat of the task a briefing item's Make a Task made.
    private func briefingTask(trigger: String, snippet: String) async throws -> String {
        let appState = AppState.isolated()
        appState.databaseManager = manager
        let briefing = try await pool.write { db in
            try TestDatabase.insertInboxItem(db, triggerType: trigger, snippet: snippet)
            let id = db.lastInsertedRowID
            try TestDatabase.insertBriefing(
                db, date: "2026-10-22", attention: #"[{"text":"Answer Ann","source_type":"inbox","source_id":"\#(id)"}]"#)
            return try BriefingQueries.fetchByDate(db, date: "2026-10-22")
        }
        let shown = try XCTUnwrap(briefing)
        let failure = await appState.makeTask(from: .attention(try XCTUnwrap(shown.parsedAttention.first)), briefing: shown)
        XCTAssertNil(failure)
        let id = try XCTUnwrap(appState.pendingTargetID)
        let target = try await pool.read { db in try TargetQueries.fetchByID(db, id: id) }
        return TargetChatViewModel.buildSystemPrompt(target: try XCTUnwrap(target), dbPool: pool, memoryChatEnabled: false)
    }
}
