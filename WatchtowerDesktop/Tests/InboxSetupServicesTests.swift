import Darwin
import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The three services of the Inbox setup: the tower's read and save, the
/// draft's child process, and the kept words' row.
@MainActor
final class InboxSetupServicesTests: XCTestCase {
    private var stub: DraftStub!
    private var clock: TowerTestClock!

    override func setUp() async throws {
        stub = try DraftStub()
        clock = TowerTestClock()
    }

    override func tearDown() async throws {
        stub.killAndRemove()
    }

    // MARK: - The tower

    func testSameListSameKeyOtherListOtherKey() async throws {
        let tower = KeyRecordingTower()
        let service = InboxSetupTowerLive(tower: tower) { .failure(TowerFailure(kind: .down, sentence: "")) }
        let release = rule("channel:release", label: "Skip #release")
        let demo = rule("project:DEMO", label: "Keep DEMO-12")

        try await service.save(state: "done", words: "less of #release", revision: 3, rules: [release, demo])
        try await service.save(state: "done", words: "less of #release", revision: 3, rules: [release, demo])
        try await service.save(state: "done", words: "less of #release", revision: 3, rules: [release])
        try await service.save(state: "done", words: "less of #release", revision: 3, rules: [demo, release])
        try await service.save(state: "done", words: "more of #release", revision: 3, rules: [release, demo])
        try await service.save(state: "done", words: "less of #release", revision: 4, rules: [release, demo])
        try await service.save(state: "skipped", words: "less of #release", revision: 3, rules: [release, demo])

        let keys = tower.keys
        XCTAssertEqual(keys.count, 7)
        XCTAssertEqual(keys[0], keys[1], "the same save keeps its key, so its request id")
        XCTAssertEqual(Set(keys).count, 6, "any other content is another save")
        for key in keys {
            XCTAssertNotNil(key.wholeMatch(of: #/inbox\.setup\.save\|[0-9a-f]{64}/#), key)
        }
    }

    func testRefusalKeepsItsCodeAndSentence() async throws {
        let tower = FakeScreenTower()
        tower.next(.inboxSetupSave, .refused("The rules changed meanwhile.", code: .changed))
        tower.next(.inboxSetupSave, .failed(TowerText.daemonDown))
        let service = InboxSetupTowerLive(tower: tower) {
            .failure(TowerFailure(kind: .down, sentence: TowerText.daemonDown))
        }

        await assertThrows(TowerWriteError("The rules changed meanwhile.", code: .changed)) {
            try await service.save(state: "done", words: "w", revision: 1, rules: [])
        }
        await assertThrows(TowerWriteError(TowerText.daemonDown)) {
            try await service.save(state: "done", words: "w", revision: 1, rules: [])
        }
        await assertThrows(TowerWriteError(TowerText.daemonDown)) { _ = try await service.get() }
        let sent = try XCTUnwrap(tower.calls(.inboxSetupSave).first?.params)
        XCTAssertEqual(sent["state"] as? String, "done")
        XCTAssertEqual(sent["words"] as? String, "w")
        XCTAssertEqual(sent["revision"] as? Int, 1)
    }

    // MARK: - The draft

    func testDraftSendsWordsOnStandardInputOnly() async throws {
        try stub.script("""
        printf '%s\\n' "$@" > "$DIR/argv"
        env > "$DIR/env"
        cat > "$DIR/stdin"
        echo '{"rules":[{"key":"k1","action":"mute","label":"Skip #release","origin":"words","channels":["1:C1"]}],"wishes":["No rule"]}'
        """)

        let draft = try await makeDraft().draft(
            words: "quieter-word <b>", important: [InboxSetupMark(kind: "person", id: "1:U1")])

        XCTAssertEqual(draft.rules.map(\.label), ["Skip #release"])
        XCTAssertEqual(draft.rules.first?.channels, ["1:C1"])
        XCTAssertEqual(draft.wishes, ["No rule"])
        XCTAssertEqual(stub.read("argv"), "inbox\nsetup\ndraft\n--json\n")
        let environment = try XCTUnwrap(stub.read("env"))
        XCTAssertFalse(environment.contains("quieter-word"))
        XCTAssertFalse(environment.contains(CLIOrigin.environmentKey), "the owner's gesture is no background call")
        let input = try XCTUnwrap(stub.read("stdin"))
        let sent = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(input.utf8)) as? [String: Any])
        XCTAssertEqual(sent["words"] as? String, "quieter-word <b>")
        XCTAssertEqual(sent["important"] as? [[String: String]], [["kind": "person", "id": "1:U1"]])
    }

    func testDraftFailureIsTheCommandsLine() async throws {
        try stub.script("cat > /dev/null; echo 'a log line' >&2; echo 'Error: no provider' >&2; echo >&2; exit 1")
        await assertThrows(InboxSetupDraftError("no provider")) { try await self.draftOnce() }
    }

    func testDraftUnreadableAnswer() async throws {
        try stub.script("cat > /dev/null; echo '{'")
        await assertThrows(InboxSetupDraftError("the AI's answer could not be read")) { try await self.draftOnce() }
    }

    func testDraftWithoutTheToolSaysSo() async {
        let draft = InboxSetupDraftCLI(binaryPath: { nil }, environment: { [:] }, clock: clock)
        do {
            _ = try await draft.draft(words: "w", important: [])
            XCTFail("no error")
        } catch {
            XCTAssertEqual(error.localizedDescription, "The watchtower command-line tool was not found.")
        }
    }

    func testWatchdogEndsAHungCall() async throws {
        try stub.script(DraftStub.hangs)
        let service = makeDraft()
        let call = Task { try await service.draft(words: "w", important: []) }
        await clock.waitForSleeper(at: .seconds(100))
        let pids = try await startedPIDs()

        clock.advance(by: .seconds(99))
        XCTAssertTrue(pids.all.allSatisfy { kill($0, 0) == 0 }, "not ended early")
        clock.advance(by: .seconds(1))

        await assertThrows(InboxSetupDraftError("No answer from the AI in 90 seconds")) { _ = try await call.value }
        await assertGone(pids)
    }

    func testCancelEndsTheWholeGroup() async throws {
        try stub.script(DraftStub.hangs)
        let service = makeDraft()
        let call = Task { try await service.draft(words: "w", important: []) }
        await clock.waitForSleeper(at: .seconds(100))
        let pids = try await startedPIDs()

        call.cancel()

        do {
            _ = try await call.value
            XCTFail("a cancelled call answered")
        } catch {
            XCTAssertTrue(error is CancellationError, "\(error)")
        }
        await assertGone(pids)
        XCTAssertEqual(clock.sleeperCount, 0, "the watchdog went with the call")
    }

    /// The command may need a few seconds to end its provider, which is out of
    /// reach of the app's signals. The kill's delay runs on real time, so the
    /// stub does too: 1.5 s, past `terminateGroup`'s default of 1 s.
    func testACancelledCommandHasTimeToCleanUp() async throws {
        try stub.script(DraftStub.cleansUpSlowly)
        let service = makeDraft()
        let call = Task { try await service.draft(words: "w", important: []) }
        await clock.waitForSleeper(at: .seconds(100))
        let pids = try await startedPIDs()

        call.cancel()

        await assertThrows(CancellationError.self) { _ = try await call.value }
        XCTAssertNil(stub.read("cleaned"), "the screen does not wait for the clean-up")
        XCTAssertEqual(kill(pids.command, 0), 0, "nor for the command's end")
        await assertGone(pids)
        XCTAssertEqual(stub.read("cleaned"), "cleaned up\n", "killed before it was done")
    }

    /// A test that fails before the stub has told its pids leaves none of it.
    func testCleanUpEndsAStubThatToldNoPIDs() async throws {
        try stub.script(DraftStub.hangs)
        let service = makeDraft()
        let call = Task { try await service.draft(words: "w", important: []) }
        let pids = try await startedPIDs()
        try FileManager.default.removeItem(at: stub.directory.appendingPathComponent("pids"))

        stub.killAndRemove()

        await assertGone(pids)
        await assertThrows(InboxSetupDraftError.self) { _ = try await call.value }
    }

    // MARK: - The kept words

    func testKeptWordsRoundTripAndRemoval() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let store = InboxSetupWordsTable(reader: pool, tower: FakeChatTower(db: pool))
        let kept = InboxSetupKept(
            words: "less of #release\nand \"quotes\"",
            important: [InboxSetupMark(kind: "person", id: "1:U1")],
            notReally: [InboxSetupMark(kind: "project", id: "DEMO")])

        try await store.write(kept)
        let read = try await store.read()
        XCTAssertEqual(read, .kept(kept))
        let text = try await pool.read { try QueuedDraftQueries.text($0, key: "inbox_setup.draft") }
        XCTAssertNotNil(text, "under the setup's own key")

        try await store.write(nil)
        let after = try await store.read()
        XCTAssertEqual(after, .none)
    }

    func testAFailedWriteThrowsItsReason() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let tower = FakeChatTower(db: pool)
        tower.refuse(.chatDraftSave, with: "The disk is full.")
        let store = InboxSetupWordsTable(reader: pool, tower: tower)
        do {
            try await store.write(InboxSetupKept(words: "w", important: [], notReally: []))
            XCTFail("no error")
        } catch {
            XCTAssertEqual(error.localizedDescription, "The disk is full.")
        }
    }

    func testUnreadableIsNotNone() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let store = InboxSetupWordsTable(reader: pool, tower: FakeChatTower(db: pool))
        let empty = try await store.read()
        XCTAssertEqual(empty, .none, "a missing row")

        try pool.close()
        do {
            let read = try await store.read()
            XCTFail("a closed database read as \(read)")
        } catch {
            XCTAssertTrue(error is DatabaseError, "\(error)")
        }
    }

    func testDamagedTextIsDamaged() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let store = InboxSetupWordsTable(reader: pool, tower: FakeChatTower(db: pool))
        for text in ["x", "{}", ""] {
            try await pool.write { try QueuedDraftQueries.save($0, key: "inbox_setup.draft", text: text, at: Date()) }
            let read = try await store.read()
            XCTAssertEqual(read, .damaged, text)
        }
    }

    /// No chat has the kind `inbox_setup`, so no `EmbeddedChatKey` starts
    /// with "inbox_setup." and no chat reads or clears the setup's row.
    func testNoChatReadsTheSetupDraft() throws {
        let tests = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let sources = tests.deletingLastPathComponent().appendingPathComponent("Sources")
        let walker = try XCTUnwrap(FileManager.default.enumerator(at: sources, includingPropertiesForKeys: nil))
        var kinds: Set<String> = []
        var holders: Set<String> = []
        for case let url as URL in walker where url.pathExtension == "swift" {
            let text = try String(contentsOf: url, encoding: .utf8)
            for match in text.matches(of: #/[cC]ontextType(?:: String)?\s*[:=]\s*"([^"]+)"/#) { kinds.insert(String(match.1)) }
            if text.contains("\"inbox_setup") { holders.insert(url.lastPathComponent) }
        }
        XCTAssertTrue(kinds.isSuperset(of: ["target", InboxTuningChatSurface.contextType, AskExplainKey.contextType]),
                      "the scan finds the chats' kinds: \(kinds.sorted())")
        for kind in kinds {
            let key = EmbeddedChatKey(contextType: kind, contextID: "draft", conversationID: 1).description
            XCTAssertFalse(key.hasPrefix("inbox_setup."), key)
        }
        XCTAssertEqual(holders, ["InboxSetupServices.swift"], "only the setup names its key")
    }

    // MARK: - Helpers

    private func rule(_ key: String, label: String) -> InboxRule {
        InboxRule(key: key, action: "mute", label: label, origin: "words", senders: [], channels: ["1:C1"],
                  projects: [], kinds: [], unreadable: false)
    }

    private func makeDraft() -> InboxSetupDraftCLI {
        let path = stub.executable.path
        let environment = ["PATH": "/usr/bin:/bin", "DIR": stub.directory.path, CLIOrigin.environmentKey: "background"]
        return InboxSetupDraftCLI(binaryPath: { path }, environment: { environment }, clock: clock)
    }

    private func draftOnce() async throws {
        _ = try await makeDraft().draft(words: "w", important: [])
    }

    private func assertThrows<E: Error & Equatable>(
        _ expected: E, line: UInt = #line, _ body: () async throws -> Void
    ) async {
        do {
            try await body()
            XCTFail("no error", line: line)
        } catch {
            XCTAssertEqual(error as? E, expected, "\(error)", line: line)
        }
    }

    private func assertThrows<E: Error>(
        _: E.Type, line: UInt = #line, _ body: () async throws -> Void
    ) async {
        do {
            try await body()
            XCTFail("no error", line: line)
        } catch {
            XCTAssertTrue(error is E, "\(error)", line: line)
        }
    }

    private struct NotStarted: Error {}

    /// The hanging stub and its child, once both run.
    private func startedPIDs() async throws -> DraftStub.PIDs {
        let stub = try XCTUnwrap(stub)
        guard await eventually({ stub.pids != nil }), let pids = stub.pids else { throw NotStarted() }
        return pids
    }

    private func assertGone(_ pids: DraftStub.PIDs, line: UInt = #line) async {
        let gone = await eventually { pids.all.allSatisfy { kill($0, 0) == -1 } }
        XCTAssertTrue(gone, "the group outlived the call", line: line)
    }
}

/// A tower that records each write's key and answers it done.
private final class KeyRecordingTower: TowerSending, @unchecked Sendable {
    private let lock = NSLock()
    private var recorded: [String] = []
    var keys: [String] { lock.withLock { recorded } }

    func act<Resp: Decodable & Sendable, Params: Encodable & Sendable>(
        _ command: TowerCommand, key: String, params: (String) -> Params
    ) async -> TowerActOutcome<Resp> {
        lock.withLock { recorded.append(key) }
        guard let value = try? JSONDecoder().decode(Resp.self, from: Data(#"{"revision": 1}"#.utf8)) else { return .unknown }
        return .ok(value)
    }
}

/// A fake `watchtower` in a folder of its own (`$DIR` in its environment).
private struct DraftStub {
    struct PIDs {
        let command, child: pid_t
        var all: [pid_t] { [command, child] }
    }

    /// Writes its own pid and its child's, then waits. The second more is for
    /// the trap: the child may be gone before the script's own signal has come,
    /// and a script that just ended there would skip it.
    static let hangs = "sleep 60 & echo \"$$ $!\" > \"$DIR/pids.new\"; mv \"$DIR/pids.new\" \"$DIR/pids\"; "
        + "wait; sleep 1"

    /// The same, but on SIGTERM it takes 1.5 s to finish.
    static let cleansUpSlowly = "trap 'sleep 1.5; echo cleaned up > \"$DIR/cleaned\"; exit 1' TERM; " + hangs

    let directory: URL
    var executable: URL { directory.appendingPathComponent("watchtower") }

    init() throws {
        directory = FileManager.default.temporaryDirectory.appendingPathComponent("inbox-setup-stub-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    }

    func script(_ body: String) throws {
        try "#!/bin/sh\n\(body)\n".write(to: executable, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: executable.path)
    }

    func read(_ name: String) -> String? {
        try? String(contentsOf: directory.appendingPathComponent(name), encoding: .utf8)
    }

    /// nil until the script has written both.
    var pids: PIDs? {
        let written = (read("pids") ?? "").split(whereSeparator: \.isWhitespace).compactMap { pid_t($0) }
        guard written.count == 2, written.allSatisfy({ $0 > 1 }) else { return nil }
        return PIDs(command: written[0], child: written[1])
    }

    /// The command leads its group. A group is ended only while a process
    /// that is surely the stub's is in it: one that runs this folder's script,
    /// or the child, still in the group it was started in.
    func killAndRemove() {
        var groups = Set(running().map(getpgid))
        if let pids, getpgid(pids.child) == pids.command { groups.insert(pids.command) }
        for group in groups where group > 1 && group != getpgrp() { killpg(group, SIGKILL) }
        try? FileManager.default.removeItem(at: directory)
    }

    /// The processes that run the script: its path is in their arguments, and
    /// no other folder has its name.
    private func running() -> [pid_t] {
        guard FileManager.default.fileExists(atPath: executable.path) else { return [] }
        let search = Process()
        let output = Pipe()
        search.executableURL = URL(fileURLWithPath: "/usr/bin/pgrep")
        search.arguments = ["-f", directory.lastPathComponent]
        search.standardOutput = output
        do { try search.run() } catch {
            XCTFail("the stub could not be looked for: \(error)")
            return []
        }
        let found = output.fileHandleForReading.readDataToEndOfFile()
        search.waitUntilExit()
        return String(bytes: found, encoding: .utf8)?.split(whereSeparator: \.isWhitespace).compactMap { pid_t($0) } ?? []
    }
}
