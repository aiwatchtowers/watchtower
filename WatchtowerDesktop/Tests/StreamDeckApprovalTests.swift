import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// An approval signed on the Stream Deck, from the message to the stored
/// answer (spec 2026-12-25 Stream Deck reviews §4). The clock, the lock, the
/// keychain and the composed text are the test's; `receive` is called
/// directly, so nothing goes on the distributed bus.
@MainActor
final class StreamDeckApprovalTests: XCTestCase {
    /// Texts no log line may carry. The spaces are signed as they are stored.
    nonisolated private static let title = " Zebra fence "
    nonisolated private static let finding = "Quokka gate stays open"
    nonisolated private static let words = "Say who closes it"
    nonisolated private static let snapshot = "# Fence\nThe gate closes at night.\n"
    /// A settled loop's ledger: two findings, both resolved.
    nonisolated private static let resolved = """
        [{"key":"bs1","kind":"blind_spot","text":"\(finding)","note":"","round":1,
          "reply":{"key":"bs1","reply":"fixed","note":"now it closes"},"verdict":"resolved","verdict_note":"ok","settled":2},
         {"key":"da1","kind":"decided_alone","text":"Green paint","note":"","round":1,
          "reply":{"key":"da1","reply":"fixed","note":"blue"},"verdict":"resolved","verdict_note":"ok","settled":2}]
        """

    private static let unfinished = "The Stream Deck did not approve this: a comment is not finished."
    private static let notSaved = "The Stream Deck did not approve this: a Fix comment could not be saved."
    private static let openHere = "The Stream Deck did not approve this: open the review here."

    private var pool: DatabasePool!
    private var path = ""
    private var suite = ""
    private var folder: URL!
    private var defaults: UserDefaults!
    private var keys: StreamDeckKeyStore!
    private var center: TerminalCenter!
    private var process: FakeTerminalSession!
    private var vm: WorkbenchesViewModel!
    private var threads: SpecReviewThreadCenter!
    private var receiver: StreamDeckAnswerReceiver!
    private var project: Int64 = 0
    private var session: TerminalSession!
    private var mac = FakeMac()

    /// The receiver's surroundings.
    @MainActor
    private final class FakeMac {
        var now = Date(timeIntervalSince1970: 1_700_000_000)
        var uptime = Duration.seconds(1_000)
        var locked = false
        var composing = false
        var workbenches: WorkbenchesViewModel?
        var threads: SpecReviewThreadCenter?
        /// Runs after the ask is read and its MAC is checked, before the review is loaded.
        var onCommit: (() -> Void)?
        /// Runs when the receiver asks whether a field is composing: the last look.
        var onLastLook: (() -> Void)?
        var log: [String] = []

        var environment: StreamDeckAnswerReceiver.Environment {
            .init(
                now: { self.now },
                uptime: { self.uptime },
                isLocked: { self.locked },
                workbenches: { self.workbenches },
                threadCenter: { self.threads },
                commitText: { self.onCommit?() },
                isComposing: {
                    self.onLastLook?()
                    return self.composing
                },
                quickRun: { nil },
                reply: { _ in },
                log: { self.log.append($0) })
        }

        /// Runs `change` once the review's load has started: the main actor
        /// is free for it only when the load waits for its first read.
        func duringTheLoad(_ change: @escaping @MainActor () -> Void) {
            onCommit = { Task { @MainActor in change() } }
        }
    }

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        suite = "StreamDeckApprovalTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent(suite, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)

        let process = FakeTerminalSession()
        self.process = process
        center = TerminalCenter(makeProcess: { process }, signaller: ProcessGroupSignaller(
            signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in }))
        center.shell = { "/bin/zsh" }
        center.copyToClipboard = { _ in }
        let cli = WorkbenchCLI(runner: FakeCLIRunner())
        vm = WorkbenchesViewModel(dbPool: pool, cli: cli, defaults: defaults, terminalCenter: center)
        vm.asks.hasHookState = { _ in true }
        vm.asks.refreshStates = { true }
        vm.asks.holdSleep = { _ in try? await parkUntilTaskCancelled() }
        threads = SpecReviewThreadCenter(dbPool: pool, cli: cli, delivery: SessionLineDelivery(terminalCenter: nil))

        let folderPath = folder.path
        (project, session) = try await pool.write { d in
            let project = try TestDatabase.insertWorkbench(d, folder: folderPath)
            return (project, try TerminalSessionQueries.create(
                d, .init(projectID: project, kind: .shell, title: "zsh", folderPath: folderPath)))
        }
        center.start(session, fresh: true)

        keys = StreamDeckKeyStore(
            defaults: defaults, keychain: FakeStreamDeckKeychain(), listener: FakeStreamDeckKeyListener()) { _ in }
        keys.turnOn()
        mac = FakeMac()
        mac.workbenches = vm
        mac.threads = threads
        receiver = StreamDeckAnswerReceiver(keys: keys, environment: mac.environment)
    }

    override func tearDown() async throws {
        vm?.asks.stop()
        defaults?.removePersistentDomain(forName: suite)
        if let folder { try? FileManager.default.removeItem(at: folder) }
        if !path.isEmpty { TestDatabase.cleanup(path: path) }
    }

    // MARK: - Helpers

    /// A `spec_reviews` row as the database stores it.
    private struct Review: Decodable {
        var status = "done"
        var loop = "owner"
        var loopEnd = "settled"
        var ledger = StreamDeckApprovalTests.resolved
        var openItems = "[]"

        private enum CodingKeys: String, CodingKey {
            case status, loop, ledger
            case loopEnd = "loop_end"
            case openItems = "open_items"
        }
    }

    /// An open review of the running session. Without `review` its document
    /// has no reviewer.
    private func fileReview(
        _ docType: String = "design",
        review: Review? = nil,
        kind: String = "review",
        payload: String = "{}",
        previous: Int64? = nil
    ) async throws -> Int64 {
        let (project, sessionID) = (project, session.id)
        return try await pool.write { d in
            let id = try TestDatabase.insertOwnerAsk(
                d, projectID: project, sessionID: sessionID, kind: kind, title: Self.title, payload: payload,
                docPath: kind == "review" ? "docs/fence.md" : "")
            try d.execute(
                sql: "UPDATE owner_asks SET doc_type = ?, doc_snapshot = ?, previous_ask_id = ? WHERE id = ?",
                arguments: [docType, Self.snapshot, previous, id])
            if let review {
                try d.execute(
                    sql: """
                        INSERT INTO spec_reviews (ask_id, status, result, queued_at, loop, round, ledger, open_items, loop_end)
                        VALUES (?, ?, '', '2026-12-25T10:00:00Z', ?, 2, ?, ?, ?)
                        """,
                    arguments: [id, review.status, review.loop, review.ledger, review.openItems, review.loopEnd])
            }
            return id
        }
    }

    private func execute(_ sql: String, _ arguments: StatementArguments = []) async throws {
        try await pool.write { try $0.execute(sql: sql, arguments: arguments) }
    }

    /// Every column of the ask's row.
    private func row(_ ask: Int64) async throws -> [String: DatabaseValue] {
        try await pool.read { d in
            let row = try XCTUnwrap(Row.fetchOne(d, sql: "SELECT * FROM owner_asks WHERE id = ?", arguments: [ask]))
            return Dictionary(uniqueKeysWithValues: row.map { ($0.0, $0.1) })
        }
    }

    private func storedAnswer(_ ask: Int64) async throws -> OwnerAskAnswer? {
        let stored = try await row(ask)
        guard stored["status"] == "answered".databaseValue else { return nil }
        return try OwnerAskAnswer.decode(XCTUnwrap(stored["answer"].flatMap(String.fromDatabaseValue)))
    }

    /// The model a drawer open on `ask` holds.
    private func drawer(_ ask: Int64, chats: EmbeddedChatCenter? = nil) async throws -> SpecReviewModel {
        let stored = try await vm.asks.storedAsk(askID: ask, projectID: project)
        let model = SpecReviewModel(
            ask: try XCTUnwrap(stored), dbPool: pool, cli: try XCTUnwrap(vm.cli), asks: vm.asks, chats: chats,
            chatWrites: .fake(pool), threadCenter: threads)
        await model.load()
        return model
    }

    /// The Fix text typed for `key` on `ask`, as its field leaves it.
    private func typeFix(_ key: String, on ask: Int64, drafting: Bool = false) {
        threads.fixDrafts[fixKey(key, ask)] = SpecReviewFixDraft(
            text: Self.words, ownerTyped: !drafting, isDrafting: drafting)
    }

    private func fixKey(_ key: String, _ ask: Int64) -> String {
        SpecReviewThreadKey.contextID(workbenchID: project, rootAskID: ask, itemKey: key)
    }

    private struct Key {
        let id: String
        let bytes: Data
    }

    private func currentKey() throws -> Key {
        Key(id: try XCTUnwrap(keys.keyID), bytes: try XCTUnwrap(try keys.key()))
    }

    /// **Approve** as the plugin signs it.
    private func press(
        _ ask: Int64,
        docType: String = "design",
        title: String = title,
        project: Int64? = nil,
        age: Int64 = 0,
        nonce: String = UUID().uuidString.lowercased(),
        key: Key? = nil
    ) throws -> StreamDeckReviewMessage {
        let key = try key ?? currentKey()
        return StreamDeckReviewMessage(
            v: 2, key: key.id, ask: ask, project: project ?? self.project, verdict: "approved", nonce: nonce,
            at: Int64(mac.now.timeIntervalSince1970) - age, mac: "")
            .signed(key: key.bytes, docType: docType, title: title)
    }

    /// `message` is refused as `expected`: the ask's row stays as it is,
    /// nothing is typed, the drawer says `sentence` (nil = nothing), and the
    /// one log line is the reason and the ask's number.
    private func assertRefused(
        _ message: StreamDeckReviewMessage,
        _ expected: StreamDeckAnswerReceiver.Refusal,
        sentence: String? = nil,
        row unchanged: Int64? = nil,
        _ name: String = "",
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws {
        let ask = unchanged ?? message.ask
        let before = try await row(ask)
        let typedBefore = process.inputs
        mac.log = []
        let refusal = await receiver.receive(try message.json())
        XCTAssertEqual(refusal, expected, name, file: file, line: line)
        let after = try await row(ask)
        XCTAssertEqual(after, before, "\(name): the ask changed", file: file, line: line)
        XCTAssertEqual(process.inputs, typedBefore, "\(name): something was typed", file: file, line: line)
        XCTAssertEqual(vm.asks.answerErrors[message.ask], sentence, name, file: file, line: line)
        // The whole line, so no text, key or MAC can be in it. Only an
        // unreadable key's line also carries the keychain's status.
        XCTAssertEqual(
            mac.log, ["StreamDeckAnswer: press on ask #\(message.ask) refused: \(expected.rawValue)"],
            name, file: file, line: line)
    }

    private func assertApproved(
        _ message: StreamDeckReviewMessage, _ name: String = "", file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        mac.log = []
        let refusal = await receiver.receive(try message.json())
        XCTAssertNil(refusal, name, file: file, line: line)
        let stored = try await storedAnswer(message.ask)
        XCTAssertEqual(stored?.verdict, .approved, name, file: file, line: line)
        XCTAssertNil(vm.asks.answerErrors[message.ask], name, file: file, line: line)
        XCTAssertEqual(mac.log, [], name, file: file, line: line)
    }

    // MARK: - AGENT-07

    private struct ReadyFixture: Decodable {
        struct Case: Decodable {
            let name: String
            let docType: String
            let row: Review?
            let deck: String

            private enum CodingKeys: String, CodingKey {
                case name, row, deck
                case docType = "doc_type"
            }
        }

        let cases: [Case]
    }

    private static let desktop = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent()

    /// The cases the plugin's tests read too, so the Mac accepts a press on
    /// exactly the reviews the deck shows **Approve** for.
    func testAgent07_ReviewWithOpenPointsWritesNothing() async throws {
        let url = Self.desktop.deletingLastPathComponent().appendingPathComponent("streamdeck/testdata/review-ready.json")
        let cases = try JSONDecoder().decode(ReadyFixture.self, from: Data(contentsOf: url)).cases
        XCTAssertEqual(Set(cases.map(\.deck)), ["ready", "open", "other"])
        for item in cases {
            let ask = try await fileReview(item.docType, review: item.row)
            let message = try press(ask, docType: item.docType)
            if item.deck == "ready" {
                try await assertApproved(message, item.name)
            } else {
                try await assertRefused(message, .notApprovable, sentence: Self.openHere, item.name)
            }
        }

        // The owner has already picked **Author is right** on the dispute.
        let disputed = try XCTUnwrap(cases.first { $0.name.contains("disputed") })
        let ask = try await fileReview(disputed.docType, review: disputed.row)
        let entries = try await drawer(ask).disputes
        for entry in entries { _ = await try drawer(ask).pick(entry.item.key, reviewerRight: false).value }
        let left = try await drawer(ask).unpickedDisputeCount
        XCTAssertEqual(entries.count, 1)
        XCTAssertEqual(left, 0)
        try await assertRefused(
            try press(ask, docType: disputed.docType), .notApprovable, sentence: Self.openHere, "the dispute is marked")
    }

    /// The deck does not look inside an entry; the Mac cannot read these.
    func testAWrongTypedEntryIsNotApproved() async throws {
        let entry = #"[{"key":"bs1","text":"x","round":"1","verdict":"resolved"}]"#
        let cases: [(String, Review)] = [
            ("a ledger entry", Review(ledger: entry)),
            ("an open item", Review(openItems: entry)),
            ("the ledger holds a null", Review(ledger: "[null]"))
        ]
        for (name, review) in cases {
            let ask = try await fileReview("spec", review: review)
            try await assertRefused(try press(ask, docType: "spec"), .notApprovable, sentence: Self.openHere, name)
        }
    }

    /// The reviewer's result: the Mac shows nothing of an unreadable one, so
    /// the owner looks first. None at all is a review that found nothing.
    func testAnUnreadableResultIsNotApproved() async throws {
        let ask = try await fileReview("spec", review: Review())
        for result in ["not json", #"{"blind_spots":"none"}"#] {
            try await execute("UPDATE spec_reviews SET result = ? WHERE ask_id = ?", [result, ask])
            try await assertRefused(try press(ask, docType: "spec"), .notApprovable, sentence: Self.openHere, result)
        }
        try await execute("UPDATE spec_reviews SET result = '' WHERE ask_id = ?", [ask])
        try await assertApproved(try press(ask, docType: "spec"), "no result")
    }

    func testAgent07_ReviewBadMACWritesNothing() async throws {
        let ask = try await fileReview("spec", review: Review())
        let other = try await fileReview("spec", review: Review())
        let good = try press(ask, docType: "spec")
        let keyID = try currentKey().id
        func with(ask: Int64? = nil, mac: String) -> StreamDeckReviewMessage {
            StreamDeckReviewMessage(
                v: 2, key: good.key, ask: ask ?? good.ask, project: good.project, verdict: good.verdict,
                nonce: good.nonce, at: good.at, mac: mac)
        }
        // An answer's MAC over the same document type and title.
        let answerMAC = StreamDeckMessage(
            v: 2, key: good.key, ask: ask, project: project, option: 0, nonce: good.nonce, at: good.at, mac: "")
            .signed(key: try currentKey().bytes, questionID: "spec", label: Self.title).mac
        let cases: [(String, StreamDeckReviewMessage)] = [
            ("another key", try press(ask, docType: "spec", key: Key(id: keyID, bytes: Data(0..<32)))),
            ("another title", try press(ask, docType: "spec", title: "Another fence")),
            ("the title trimmed", try press(ask, docType: "spec", title: Self.title.trimmingCharacters(in: .whitespaces))),
            ("another document type", try press(ask, docType: "plan")),
            ("another ask", with(ask: other, mac: good.mac)),
            ("an answer's MAC", with(mac: answerMAC)),
            ("no MAC", with(mac: ""))
        ]
        for (name, message) in cases {
            try await assertRefused(message, .badMAC, name)
        }
        // Changed after the deck showed them.
        for (column, value, stored) in [("title", "Another fence", Self.title), ("doc_type", "plan", "spec")] {
            try await execute("UPDATE owner_asks SET \(column) = ? WHERE id = ?", [value, ask])
            try await assertRefused(good, .badMAC, "\(column) changed")
            try await execute("UPDATE owner_asks SET \(column) = ? WHERE id = ?", [stored, ask])
        }
        // A forged message does not use up the nonce of the real one.
        try await assertApproved(good)
    }

    func testAgent07_ReviewSwitchOffLockedOldOrRepeatedWritesNothing() async throws {
        let ask = try await fileReview()
        let other = try await fileReview()
        let signed = try press(ask)
        let oldKey = try currentKey()
        keys.turnOff()
        try await assertRefused(signed, .off, "off")
        keys.turnOn()
        try await assertRefused(try press(ask, key: oldKey), .otherKey, "off and on, the old key")

        mac.locked = true
        try await assertRefused(try press(ask), .locked, "locked")
        mac.locked = false

        try await assertRefused(try press(ask, age: 5), .old, "5 s old")
        try await assertRefused(try press(ask, age: -2), .old, "2 s ahead")

        try await assertRefused(try press(ask, project: project + 1), .askClosed, "another workbench")

        let good = try press(ask, age: 4)
        try await assertApproved(good, "4 s old")
        try await assertRefused(good, .repeated, "the same message twice")
        try await assertRefused(try press(other, nonce: good.nonce), .repeated, "its nonce on another review")
        // One memory for both kinds of press.
        let key = try currentKey()
        let answer = StreamDeckMessage(
            v: 1, key: key.id, ask: other, project: project, option: 0, nonce: good.nonce,
            at: Int64(mac.now.timeIntervalSince1970), mac: "").signed(key: key.bytes, questionID: "q1", label: "Yes")
        let refusal = await receiver.receive(try answer.json())
        XCTAssertEqual(refusal, .repeated, "its nonce on an answer")
        let untouched = try await storedAnswer(other)
        XCTAssertNil(untouched)
    }

    // MARK: - PROJ-12

    /// **Approve** on the deck is the drawer's **Approve**: the same comments
    /// and note, the same delivery, the same bytes typed.
    func testProj12_DeckApproveStoresTheDrawersAnswerAndDelivery() async throws {
        let (clicked, pressed) = (
            try await fileReview("spec", review: Review()), try await fileReview("spec", review: Review()))
        let anchor = CommentAnchor(quote: "at night", prefix: "The gate closes ", suffix: ".", heading: "Fence")
        let comment = OwnerAskCommentDraft(anchor: anchor, body: "Which hour?")
        for ask in [clicked, pressed] {
            vm.asks.editDraft(ask) {
                $0.comments = [comment]
                $0.note = "Go on"
            }
            await try drawer(ask).mark("bs1", .comment, body: "Still open for me")
            typeFix("da1", on: ask)
        }

        let result = try await drawer(clicked).approve()
        XCTAssertEqual(result, .delivered(.submitted))
        let clickedBytes = process.inputs
        XCTAssertEqual(clickedBytes.count, 2, "one paste and its Return")

        // Stored before the line is typed.
        var statusWhenTyped: String?
        process.host.onRequest = { [pool] in
            statusWhenTyped = try? pool?.read {
                try String.fetchOne($0, sql: "SELECT status FROM owner_asks WHERE id = ?", arguments: [pressed])
            }
        }
        try await assertApproved(try press(pressed, docType: "spec"))
        XCTAssertEqual(statusWhenTyped, "answered")

        XCTAssertNil(threads.fixDrafts[fixKey("da1", pressed)], "the Fix text is saved")
        try await assertSameAnswer(
            pressed, as: clicked, typed: clickedBytes, holding: ["Which hour?", "Go on", "Still open for me", Self.words])
    }

    /// The same for a design, which the classic drawer shows.
    func testProj12_DeckApproveOfADesignStoresTheClassicDrawersAnswer() async throws {
        let (clicked, pressed) = (try await fileReview(), try await fileReview())
        let anchor = CommentAnchor(quote: "at night", prefix: "The gate closes ", suffix: ".", heading: "Fence")
        let comment = OwnerAskCommentDraft(anchor: anchor, body: "Which hour?")
        for ask in [clicked, pressed] {
            vm.asks.editDraft(ask) {
                $0.comments = [comment]
                $0.note = "Go on"
            }
        }
        let stored = try await vm.asks.storedAsk(askID: clicked, projectID: project)
        let delivery = await vm.asks.answer(try XCTUnwrap(stored), verdict: .approved)
        XCTAssertEqual(delivery, .submitted)
        let clickedBytes = process.inputs
        XCTAssertEqual(clickedBytes.count, 2, "one paste and its Return")

        try await assertApproved(try press(pressed))
        try await assertSameAnswer(pressed, as: clicked, typed: clickedBytes, holding: ["Which hour?", "Go on"])
    }

    /// `pressed` holds the answer `clicked` holds, with `texts` in it, and its
    /// line was typed after `clickedBytes` and differs only in the number.
    private func assertSameAnswer(
        _ pressed: Int64, as clicked: Int64, typed clickedBytes: [[UInt8]], holding texts: [String]
    ) async throws {
        let (clickedRow, pressedRow) = (try await row(clicked), try await row(pressed))
        XCTAssertEqual(pressedRow["answer"], clickedRow["answer"])
        XCTAssertEqual(pressedRow["status"], clickedRow["status"])
        let answer = try XCTUnwrap(pressedRow["answer"].flatMap(String.fromDatabaseValue))
        for text in texts { XCTAssertTrue(answer.contains(text), "\(text): \(answer)") }
        XCTAssertEqual(vm.asks.answerNotices[pressed]?.text, vm.asks.answerNotices[clicked]?.text)
        let expected = try XCTUnwrap(String(bytes: clickedBytes[0], encoding: .utf8))
            .replacingOccurrences(of: "#\(clicked) ", with: "#\(pressed) ")
            .replacingOccurrences(of: "get_ask \(clicked) ", with: "get_ask \(pressed) ")
        XCTAssertEqual(process.inputs.dropFirst(2).map { String(bytes: $0, encoding: .utf8) }, [expected, "\r"])
    }

    func testAHeldLineLeavesTheMacsNotice() async throws {
        let ask = try await fileReview()
        vm.asks.needsApproval = { _ in true }
        try await assertApproved(try press(ask))
        XCTAssertEqual(process.inputs, [], "nothing reaches a permission prompt")
        XCTAssertEqual(vm.asks.quickNotices(projectID: project).map(\.ask.id), [ask])
        XCTAssertEqual(vm.asks.answerNotices[ask]?.text, OwnerAsksViewModel.answerHeldNote)
    }

    // MARK: - Which asks

    func testOnlyAReviewWithoutQuestionsIsApproved() async throws {
        let question = #"{"questions":[{"id":"q1","question":"Paint?","options":[{"label":"Yes"},{"label":"No"}]}]}"#
        let cases: [(String, Int64)] = [
            ("a question", try await fileReview(kind: "question", payload: question)),
            ("a check", try await fileReview(kind: "check", payload: #"{"checklist":[{"id":"1","text":"Launch"}]}"#)),
            ("a folder suggestion", try await fileReview(
                kind: "folder", payload: #"{"path":"/tmp/acme","repo_root":"","touches":1,"why":"tests"}"#)),
            ("a review with questions", try await fileReview(payload: question)),
            ("a payload that is not JSON", try await fileReview(payload: "not json")),
            ("a wrong-typed heading", try await fileReview(payload: #"{"focus":[{"text":"x","heading":42}]}"#))
        ]
        for (name, ask) in cases {
            try await assertRefused(try press(ask), .notApprovable, name)
        }

        // A permission request is no ask: its number names none, and it still waits.
        let permission: Int64 = 9_000
        try await execute(
            """
            INSERT INTO permission_requests (id, terminal_session_id, workbench_id, status, created_at)
            VALUES (?, ?, ?, 'pending', '2026-01-01T00:00:00Z')
            """, [permission, session.id, project])
        try await assertRefused(try press(permission), .askClosed, row: cases[0].1, "a permission request")
        let status = try await pool.read {
            try String.fetchOne($0, sql: "SELECT status FROM permission_requests WHERE id = ?", arguments: [permission])
        }
        XCTAssertEqual(status, "pending")
    }

    func testAClosedAskAndAnEarlierRoundStayAsTheyAre() async throws {
        let answered = try await fileReview()
        try await execute(
            """
            UPDATE owner_asks SET status = 'answered', answer = '{"verdict":"changes","note":"Lower"}',
                answered_at = '2026-01-01T00:00:00Z' WHERE id = ?
            """, [answered])
        try await assertRefused(try press(answered), .askClosed, "answered on the Mac")

        let first = try await fileReview()
        let shown = try press(first)
        try await execute("UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'superseded' WHERE id = ?", [first])
        let second = try await fileReview(previous: first)
        try await assertRefused(shown, .askClosed, "round 1, on the deck when round 2 was filed")
        try await assertRefused(try press(first), .askClosed, row: second, "the new round")
        let open = try await row(second)
        XCTAssertEqual(open["status"], "open".databaseValue)
    }

    // MARK: - Failures

    /// "Could not read" must never look like "no reviewer", which is ready.
    func testAFailedReadIsNotAMissingRow() async throws {
        let ask = try await fileReview()
        let signed = try press(ask)
        // After the ask's own read, which looks into the same table.
        mac.onCommit = { [pool] in
            do {
                try pool?.write { try $0.execute(sql: "DROP TABLE spec_reviews") }
            } catch {
                XCTFail("\(error)")
            }
        }
        try await assertRefused(signed, .readFailed, sentence: Self.openHere)
    }

    func testAFailedWriteLeavesTheReviewOpen() async throws {
        let ask = try await fileReview()
        try await execute("""
            CREATE TRIGGER no_answers BEFORE UPDATE ON owner_asks BEGIN SELECT RAISE(ABORT, 'disk is full'); END
            """)
        let before = try await row(ask)
        let refusal = await receiver.receive(try press(ask).json())
        XCTAssertNil(refusal, "handed on: the app reports its own failure")
        let after = try await row(ask)
        XCTAssertEqual(after, before)
        XCTAssertEqual(process.inputs, [])
        let error = try XCTUnwrap(vm.asks.answerErrors[ask])
        XCTAssertTrue(error.hasPrefix("Could not save the answer: "), error)

        try await execute("DROP TRIGGER no_answers")
        try await assertApproved(try press(ask), "a new press")
    }

    func testNoCLIIsNotOpenYet() async throws {
        let ask = try await fileReview()
        let bare = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults, terminalCenter: center)
        defer { bare.asks.stop() }
        mac.workbenches = bare
        let before = try await row(ask)
        let refusal = await receiver.receive(try press(ask).json())
        XCTAssertEqual(refusal, .notOpenYet)
        let after = try await row(ask)
        XCTAssertEqual(after, before)
        XCTAssertEqual(bare.asks.answerErrors[ask], Self.openHere)

        mac.workbenches = nil
        try await assertRefused(try press(ask), .notOpenYet, "no workspace")
    }

    func testATooLongNoteIsNotApproved() async throws {
        let ask = try await fileReview()
        vm.asks.editDraft(ask) { $0.note = String(repeating: "a", count: 4_001) }
        try await assertRefused(try press(ask), .notApprovable, sentence: Self.openHere)
        XCTAssertEqual(vm.asks.drafts.askDraft(for: ask).note.count, 4_001, "the note is kept")
    }

    // MARK: - Comments that are not finished

    func testAnUnfinishedCommentStopsTheApproval() async throws {
        let ask = try await fileReview("spec", review: Review())
        func refusesUnfinished(_ sentence: String, _ name: String, line: UInt = #line) async throws {
            try await assertRefused(try press(ask, docType: "spec"), .commentOpen, sentence: sentence, name, line: line)
        }
        let field = UUID()
        vm.asks.reportUnsavedComment(askID: ask, field: field, holdsText: true)
        try await refusesUnfinished(Self.unfinished, "unsaved text")
        vm.asks.reportUnsavedComment(askID: ask, field: field, holdsText: false)

        // The phrase was only in the field's composition; committed, the field reports it.
        mac.onCommit = { [vm] in vm?.asks.reportUnsavedComment(askID: ask, field: field, holdsText: true) }
        try await refusesUnfinished(Self.unfinished, "a phrase composed in a comment field")
        mac.onCommit = nil
        vm.asks.reportUnsavedComment(askID: ask, field: field, holdsText: false)

        mac.duringTheLoad { [vm] in vm?.asks.reportUnsavedComment(askID: ask, field: field, holdsText: true) }
        try await refusesUnfinished(Self.unfinished, "typed during the load")
        mac.onCommit = nil
        vm.asks.reportUnsavedComment(askID: ask, field: field, holdsText: false)

        typeFix("bs1", on: ask, drafting: true)
        try await refusesUnfinished(Self.unfinished, "a Fix still being drafted")

        // A discussion whose field is hidden: the drawer's model still holds its words.
        let open = try await drawer(ask)
        open.setThreadDraft("bs1", Self.words)
        try await refusesUnfinished(Self.unfinished, "a discussion and a drafted Fix")
        threads.fixDrafts = [:]
        try await refusesUnfinished(
            "The Stream Deck did not approve this: you have an unsent message in the discussion of “\(Self.finding)”.",
            "a hidden discussion")

        open.setThreadDraft("bs1", "")
        try await assertApproved(try press(ask, docType: "spec"), "all finished")
    }

    /// The words a closed drawer left in a discussion are kept, and hold no press back: nobody has them on screen.
    func testADiscussionsKeptWordsDoNotHoldAPressBack() async throws {
        let ask = try await fileReview("spec", review: Review())
        do {
            let closed = try await drawer(ask)
            closed.setThreadDraft("bs1", Self.words)
        }
        XCTAssertEqual(threads.threadDrafts[fixKey("bs1", ask)], Self.words)
        try await assertApproved(try press(ask, docType: "spec"), "the drawer is closed")
    }

    /// Words a failed reply gave back to a hidden discussion: the drawer closed and opened again, without opening it,
    /// still refuses the press and names it.
    func testAHiddenDiscussionsReturnedWordsHoldAPressBackInTheNextDrawer() async throws {
        let ask = try await fileReview("spec", review: Review())
        let pool = try XCTUnwrap(pool)
        let chats = EmbeddedChatCenter { spec, gate in
            EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: spec.key.conversationID ?? 0),
                               aiService: ScriptedAIService(), gate: gate)
        }
        func discussAndClose() async throws -> EmbeddedChatEngine {
            let closed = try await drawer(ask, chats: chats)
            closed.openThread("bs1")
            let opened = await metWithinTurns {
                closed.threadEngine("bs1") != nil && closed.threadStates["bs1"]?.preparing == nil
            }
            XCTAssertTrue(opened)
            closed.hideThread("bs1")
            return try XCTUnwrap(closed.threadEngine("bs1"))
        }
        let chat = try await discussAndClose()
        let open = try await drawer(ask, chats: chats)
        chat.draft = Self.words
        try await assertRefused(
            try press(ask, docType: "spec"), .commentOpen,
            sentence: "The Stream Deck did not approve this: you have an unsent message in the discussion of “\(Self.finding)”.",
            "a hidden discussion")
        XCTAssertNil(open.threadStates["bs1"], "looking opened nothing")
        chat.draft = ""
        try await assertApproved(try press(ask, docType: "spec"), "nothing unsent")
    }

    /// A delivered answer closes the drawer; the words in the composer of another ask are not its to drop.
    func testAnApprovalKeepsAnotherAsksComposerText() async throws {
        let kept = try await fileReview("spec", review: Review())
        for path in ["mac", "deck"] {
            let answered = try await fileReview("spec", review: Review())
            await vm.asks.load(projectID: project)
            let shown = try XCTUnwrap(vm.asks.openAsks[project]?.first { $0.id == answered })
            let other = try XCTUnwrap(vm.asks.openAsks[project]?.first { $0.id == kept })
            vm.asks.setComposerText(other, Self.words)
            vm.asks.openDrawer(shown)
            if path == "mac" {
                let result = await try drawer(answered).approve()
                guard case .delivered = result else { return XCTFail("\(result)") }
            } else {
                try await assertApproved(try press(answered, docType: "spec"), path)
            }
            XCTAssertNil(vm.asks.drawerAsk(projectID: project), path)
            XCTAssertEqual(vm.asks.composerText(askID: kept), Self.words, path)

            vm.asks.openDrawer(other)
            vm.asks.closeDrawer(projectID: project)
            XCTAssertEqual(vm.asks.composerText(askID: kept), "", "\(path): the owner closed the drawer")
        }
    }

    /// Words in the document's composer, which the review screen may have taken the place of: the drawer says how to
    /// get to them. Only a spec or a plan has **Read the spec**.
    func testAHiddenComposerTextIsNamed() async throws {
        let inDocument = "Select a passage in the document (Read the spec, if it is not open) and press Comment to see it."
        for (docType, way) in [("spec", inDocument), ("plan", inDocument),
                               ("design", "Select a passage and press Comment to see it.")] {
            let ask = try await fileReview(docType, review: docType == "design" ? nil : Review())
            let stored = try await vm.asks.storedAsk(askID: ask, projectID: project)
            let row = try XCTUnwrap(stored)
            vm.asks.setComposerText(row, Self.words)
            try await assertRefused(
                try press(ask, docType: docType), .commentOpen,
                sentence: "The Stream Deck did not approve this: a comment on the document is not finished. \(way)", docType)
            vm.asks.setComposerText(row, "")
            try await assertApproved(try press(ask, docType: docType), docType)
        }
    }

    /// Holds database blocks until it is opened; it then lets every one pass.
    private final class Gate: Sendable {
        private let semaphore = DispatchSemaphore(value: 0)

        func open() { semaphore.signal() }

        func wait() {
            semaphore.wait()
            semaphore.signal()
        }
    }

    /// A comment whose write is still under way counts, also when that write
    /// ends during the load: the review was read before it.
    func testACommentStillBeingSavedStopsTheApproval() async throws {
        let ask = try await fileReview("spec", review: Review())
        let open = try await drawer(ask)
        let pool = try XCTUnwrap(pool)
        let (writer, readers) = (Gate(), Gate())
        defer {
            writer.open()
            readers.open()
        }
        pool.asyncWriteWithoutTransaction { _ in writer.wait() }
        let saved = expectation(description: "saved")
        let write = open.saveComment("bs1", body: Self.words)
        Task {
            _ = await write.value
            readers.open()
            saved.fulfill()
        }
        try await assertRefusedAsUnfinished(ask, "the writer is held", gates: [writer, readers])
        XCTAssertTrue(vm.asks.hasUnsavedComment(askID: ask))

        // Every reader is taken before the writer goes on, so the load waits for the comment's write.
        mac.onCommit = {
            let taken = DispatchGroup()
            for _ in 0..<pool.configuration.maximumReaderCount {
                taken.enter()
                pool.asyncRead { _ in
                    taken.leave()
                    readers.wait()
                }
            }
            taken.notify(queue: .global()) { writer.open() }
        }
        try await assertRefusedAsUnfinished(ask, "saved during the load", gates: [writer, readers])
        await fulfillment(of: [saved], timeout: 10)
        XCTAssertFalse(vm.asks.hasUnsavedComment(askID: ask))
        mac.onCommit = nil

        try await assertApproved(try press(ask, docType: "spec"), "saved")
        let stored = try await row(ask)
        let answer = try XCTUnwrap(stored["answer"].flatMap(String.fromDatabaseValue))
        XCTAssertTrue(answer.contains(Self.words), answer)
    }

    /// A press that waits for a held gate, which only a broken check does,
    /// fails here; the gates then open, so the test ends.
    private func assertRefusedAsUnfinished(_ ask: Int64, _ name: String, gates: [Gate], line: UInt = #line) async throws {
        let message = try press(ask, docType: "spec")
        let ended = expectation(description: name)
        let pressing = Task {
            defer { ended.fulfill() }
            try await assertRefused(message, .commentOpen, sentence: Self.unfinished, name, line: line)
        }
        if await XCTWaiter().fulfillment(of: [ended], timeout: 10) != .completed {
            XCTFail("\(name): the press waits for the held database", line: line)
            gates.forEach { $0.open() }
        }
        try await pressing.value
    }

    func testAComposedNoteGoesWithTheApproval() async throws {
        let ask = try await fileReview()
        vm.asks.editDraft(ask) { $0.note = "Go " }
        mac.composing = true
        mac.onCommit = { [vm, mac] in
            vm?.asks.editDraft(ask) { $0.note += "on" }
            mac.composing = false
        }
        try await assertApproved(try press(ask))
        let stored = try await storedAnswer(ask)
        XCTAssertEqual(stored?.note, "Go on")
    }

    func testComposingThatStartsDuringTheLoadStopsTheApproval() async throws {
        let ask = try await fileReview()
        mac.duringTheLoad { [mac] in mac.composing = true }
        try await assertRefused(try press(ask), .commentOpen, sentence: Self.unfinished, "composing")
        mac.composing = false
        mac.onCommit = nil

        // The last thing before the answer goes is a look at the comment fields.
        let field = UUID()
        mac.onLastLook = { [vm] in vm?.asks.reportUnsavedComment(askID: ask, field: field, holdsText: true) }
        try await assertRefused(try press(ask), .commentOpen, sentence: Self.unfinished, "typed in a comment field")
    }

    func testAFixThatCannotBeSavedStopsTheApproval() async throws {
        let ask = try await fileReview("spec", review: Review())
        typeFix("da1", on: ask)
        try await execute("""
            CREATE TRIGGER no_marks BEFORE INSERT ON spec_review_marks BEGIN SELECT RAISE(ABORT, 'disk is full'); END
            """)
        try await assertRefused(try press(ask, docType: "spec"), .commentNotSaved, sentence: Self.notSaved)
        XCTAssertEqual(threads.fixDrafts[fixKey("da1", ask)]?.text, Self.words, "the text stays in its field")
    }

    /// A Fix the owner started while the others were being saved: its words
    /// are ready, but no write took them.
    func testAFixWrittenDuringTheSavesStopsTheApproval() async throws {
        let ask = try await fileReview("spec", review: Review())
        typeFix("da1", on: ask)
        let late = fixKey("bs1", ask)
        // Runs inside the write of `da1`, so before the approval goes on.
        let started = DatabaseFunction("late_fix", argumentCount: 0) { [threads] _ in
            Task { @MainActor in
                threads?.fixDrafts[late] = SpecReviewFixDraft(text: Self.words, ownerTyped: true, isDrafting: false)
            }
            return nil
        }
        try await pool.write { d in
            d.add(function: started)
            try d.execute(sql: """
                CREATE TEMP TRIGGER late_fix_trigger AFTER INSERT ON main.spec_review_marks BEGIN SELECT late_fix(); END
                """)
        }
        try await assertRefused(try press(ask, docType: "spec"), .commentNotSaved, sentence: Self.notSaved)
        XCTAssertNil(threads.fixDrafts[fixKey("da1", ask)], "the first one is saved")
        XCTAssertEqual(threads.fixDrafts[late]?.text, Self.words, "the text stays in its field")

        try await execute("DROP TRIGGER late_fix_trigger")
        try await assertApproved(try press(ask, docType: "spec"), "a new press saves it")
        XCTAssertNil(threads.fixDrafts[late])
    }

    // MARK: - Time

    func testAgeAndLockAreCheckedAgainAfterTheLoad() async throws {
        let ask = try await fileReview()
        mac.duringTheLoad { [mac] in mac.now += 5 }
        try await assertRefused(try press(ask), .old, "too old after the load")
        mac.duringTheLoad { [mac] in mac.locked = true }
        try await assertRefused(try press(ask), .locked, "locked during the load")
    }

    func testTheSwitchIsCheckedAgainAfterTheLoad() async throws {
        let ask = try await fileReview()
        mac.duringTheLoad { [keys] in keys?.turnOff() }
        try await assertRefused(try press(ask), .off, "turned off during the load")
        keys.turnOn()
        mac.duringTheLoad { [keys] in
            keys?.turnOff()
            keys?.turnOn()
        }
        try await assertRefused(try press(ask), .off, "off and on: the press's key is gone")
    }

    func testTheNextAnswerClearsTheSentence() async throws {
        let ask = try await fileReview()
        mac.composing = true
        try await assertRefused(try press(ask), .commentOpen, sentence: Self.unfinished)
        let result = try await drawer(ask).approve()
        XCTAssertEqual(result, .delivered(.submitted))
        XCTAssertNil(vm.asks.answerErrors[ask])
    }

    // MARK: - The deck and the Mac together

    func testDeckAndMacTogetherWriteOnce() async throws {
        // The Mac's click lands while the deck's press loads the review.
        let macFirst = try await fileReview()
        let open = try await drawer(macFirst)
        var click: Task<OwnerAsksViewModel.AnswerResult, Never>?
        mac.onCommit = { click = Task { await open.approve() } }
        _ = await receiver.receive(try press(macFirst).json())
        let clicked = await click?.value
        mac.onCommit = nil
        XCTAssertNotNil(clicked)
        var stored = try await storedAnswer(macFirst)
        XCTAssertEqual(stored?.verdict, .approved)
        XCTAssertEqual(process.inputs.count, 2, "one paste and its Return")

        // The click lands while the deck's answer is being typed.
        let deckFirst = try await fileReview()
        let late = try await drawer(deckFirst)
        var second: Task<OwnerAsksViewModel.AnswerResult, Never>?
        process.host.onRequest = { second = second ?? Task { await late.approve() } }
        try await assertApproved(try press(deckFirst))
        let refused = await second?.value
        XCTAssertTrue(refused == .busy || refused == .notOpen, "\(String(describing: refused))")
        XCTAssertEqual(process.inputs.count, 4)

        // **Request changes** wins: the deck does not write over it.
        process.host.onRequest = nil
        let changes = try await fileReview()
        let shown = try await drawer(changes)
        mac.onCommit = { click = Task { await shown.asks.answer(shown.ask, with: shown.answer(verdict: .changes)) } }
        _ = await receiver.receive(try press(changes).json())
        let sent = await click?.value
        XCTAssertEqual(sent, .delivered(.submitted))
        stored = try await storedAnswer(changes)
        XCTAssertEqual(stored?.verdict, .changes)
        XCTAssertEqual(process.inputs.count, 6)
    }

    // MARK: - The app's wiring

    /// The other tests replace the surroundings, so only the text can show
    /// that the running app passes its own center and looks at its own fields.
    func testTheRunningAppPassesItsThreadCenterAndItsFields() throws {
        let source = try String(
            contentsOf: Self.desktop.appendingPathComponent("Sources/Services/StreamDeckAnswerReceiver.swift"), encoding: .utf8)
        for wiring in [
            "threadCenter: { NotificationDelegate.sharedAppState?.specReviewThreadCenter },",
            "commitText: { ComposedText.commit() },",
            "isComposing: { ComposedText.isComposing },"
        ] {
            XCTAssertTrue(source.contains(wiring), wiring)
        }
    }
}
