import AppKit
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class TranscriptNotesCenterTests: XCTestCase {

    func test_generateSetsInFlightFlagAndClearsOnSuccess() async throws {
        let center = TranscriptNotesCenter()
        let fake = FakeCLIRunner(stdout: Data(
            "{\"transcript_id\": 5, \"notes_md\": \"# n\"}".utf8))
        let service = TranscriptSaveService(runner: fake)

        let done = expectation(description: "finished")
        center.generate(
            transcriptID: 5, service: service, isAllowed: { true }, readNotes: { nil }, onFinished: { done.fulfill() })
        XCTAssertTrue(center.generating.contains(5),
                      "in-flight flag must be set synchronously — it survives navigation on AppState")

        await fulfillment(of: [done], timeout: 5)
        XCTAssertFalse(center.generating.contains(5))
        XCTAssertNil(center.lastError[5])
    }

    func test_generateFailureRecordsErrorAndClearsFlag() async throws {
        let center = TranscriptNotesCenter()
        let fake = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "boom"))
        let service = TranscriptSaveService(runner: fake)

        let done = expectation(description: "finished")
        center.generate(
            transcriptID: 5, service: service, isAllowed: { true }, readNotes: { nil }, onFinished: { done.fulfill() })
        await fulfillment(of: [done], timeout: 5)

        XCTAssertFalse(center.generating.contains(5))
        XCTAssertNotNil(center.lastError[5])

        center.clearError(transcriptID: 5)
        XCTAssertNil(center.lastError[5])
    }

    func test_generateIgnoresDuplicateStartForSameTranscript() async throws {
        let center = TranscriptNotesCenter()
        let fake = FakeCLIRunner(stdout: Data(
            "{\"transcript_id\": 5, \"notes_md\": \"# n\"}".utf8))
        let service = TranscriptSaveService(runner: fake)

        let done = expectation(description: "first finished")
        center.generate(
            transcriptID: 5, service: service, isAllowed: { true }, readNotes: { nil }, onFinished: { done.fulfill() })
        center.generate(transcriptID: 5, service: service, isAllowed: { true }, readNotes: { nil }, onFinished: {
            XCTFail("second start for the same transcript must be a no-op")
        })
        await fulfillment(of: [done], timeout: 5)
    }

    // MARK: - The owner's text, the lock and the run

    private struct Failed: Error {}

    /// A write that waits for `open`, then fails when told to.
    @MainActor
    private final class Gate {
        private let stream: AsyncStream<Bool>
        private let continuation: AsyncStream<Bool>.Continuation
        /// The writes that began: the chain can't skip them any more.
        private(set) var begun: [String] = []
        private(set) var written: [String] = []

        init() { (stream, continuation) = AsyncStream<Bool>.makeStream() }

        func open(fails: Bool = false) { continuation.yield(!fails) }

        func write(_ text: String) async throws {
            begun.append(text)
            for await succeeds in stream {
                if !succeeds { throw Failed() }
                break
            }
            written.append(text)
        }
    }

    private func generated() -> FakeCLIRunner {
        FakeCLIRunner(stdout: Data("{\"transcript_id\": 1, \"notes_md\": \"# n\"}".utf8))
    }

    /// Presses Generate; the expectation is the end of the run. The fake CLI
    /// answers from the pool, so a run is waited for, not counted in turns.
    private func generate(
        _ id: Int64,
        in center: TranscriptNotesCenter,
        with runner: FakeCLIRunner,
        isAllowed: @escaping @MainActor () -> Bool = { true },
        readNotes: @escaping @MainActor () async throws -> String? = { nil }
    ) -> XCTestExpectation {
        let ended = expectation(description: "the run of \(id) ended")
        center.generate(
            transcriptID: id, service: TranscriptSaveService(runner: runner),
            isAllowed: isAllowed, readNotes: readNotes
        ) { ended.fulfill() }
        return ended
    }

    /// For what the main actor alone brings about.
    private func until(_ name: String, _ condition: () -> Bool) async {
        for _ in 0..<100_000 {
            if condition() { return }
            await Task.yield()
        }
        XCTFail("never happened: \(name)")
    }

    func testTextIsKeptUntilItsSaveLands() async {
        let center = TranscriptNotesCenter()
        let gate = Gate()
        center.save("mine", for: 1, write: gate.write)
        XCTAssertEqual(center.unsaved[1]?.text, "mine")
        XCTAssertNil(center.notes[1])
        gate.open()
        await until("the save landed") { center.unsaved[1] == nil }
        XCTAssertEqual(center.notes[1], "mine")
    }

    /// Replace, then the save fails: nothing runs, the lock opens, and the
    /// text is still there for the next tab.
    func testAFailedSaveStartsNoRunAndKeepsTheText() async {
        let center = TranscriptNotesCenter()
        let gate = Gate(), runner = generated()
        center.save("mine", for: 1, write: gate.write)
        let ended = generate(1, in: center, with: runner)
        XCTAssertTrue(center.generating.contains(1))
        gate.open(fails: true)
        await fulfillment(of: [ended], timeout: 5)
        XCTAssertEqual(center.generating, [])
        XCTAssertEqual(runner.invocations, [])
        XCTAssertEqual(center.unsaved[1]?.text, "mine")
        XCTAssertNotNil(center.saveError[1])

        // The next tab hands it over again; the old failure stops nothing.
        gate.open()
        center.save("mine", for: 1, write: gate.write)
        let endedAgain = generate(1, in: center, with: runner)
        await fulfillment(of: [endedAgain], timeout: 5)
        XCTAssertEqual(center.generating, [])
        XCTAssertEqual(runner.invocations.count, 1)
        XCTAssertNil(center.saveError[1])
        XCTAssertEqual(center.notes[1], "# n")
    }

    /// Locked from Generate on, before the save lands; and when the lock
    /// opens, the new notes are already there.
    func testTheLockHoldsFromGenerateUntilTheNewNotesAreHere() async {
        let center = TranscriptNotesCenter()
        let gate = Gate(), runner = generated()
        center.save("mine", for: 1, write: gate.write)
        let ended = generate(1, in: center, with: runner)
        for _ in 0..<50 { await Task.yield() }
        XCTAssertTrue(center.generating.contains(1))
        XCTAssertEqual(runner.invocations, [], "the save has not landed")

        var notesAtUnlock: String?
        withObservationTracking { _ = center.generating } onChange: {
            MainActor.assumeIsolated { notesAtUnlock = center.notes[1] }
        }
        gate.open()
        await fulfillment(of: [ended], timeout: 5)
        XCTAssertEqual(center.generating, [])
        XCTAssertEqual(gate.written, ["mine"])
        XCTAssertEqual(notesAtUnlock, "# n")
        XCTAssertEqual(center.revision[1], 1)
    }

    /// AI is not allowed any more once the save landed.
    func testARefusedRunOpensTheLock() async {
        let center = TranscriptNotesCenter()
        let runner = generated()
        // swiftlint:disable:next trailing_closure
        let ended = generate(1, in: center, with: runner, isAllowed: { false })
        XCTAssertTrue(center.generating.contains(1))
        await fulfillment(of: [ended], timeout: 5)
        XCTAssertEqual(center.generating, [])
        XCTAssertEqual(runner.invocations, [])
        XCTAssertNil(center.revision[1])
    }

    /// The run failed after its write: the row's notes are taken over.
    func testAFailedRunThatWroteBringsItsNotes() async {
        let center = TranscriptNotesCenter()
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "boom"))
        // swiftlint:disable:next trailing_closure
        let ended = generate(1, in: center, with: runner, readNotes: { "# written" })
        await fulfillment(of: [ended], timeout: 5)
        XCTAssertEqual(center.generating, [])
        XCTAssertEqual(center.notes[1], "# written")
        XCTAssertNotNil(center.lastError[1])
    }

    /// A failed save, then a run brings new notes: its error goes with it.
    func testARunsNotesClearTheSaveError() async {
        let center = TranscriptNotesCenter()
        center.save("mine", for: 1) { _ in throw Failed() }
        await until("the save failed") { center.saveError[1] != nil }
        let ended = generate(1, in: center, with: generated())
        await fulfillment(of: [ended], timeout: 5)
        XCTAssertNil(center.unsaved[1])
        XCTAssertNil(center.saveError[1])
    }

    /// Neither the run nor the read after it worked: the owner's notes stay,
    /// under the run's error, and the editor opens.
    func testAFailedReloadKeepsTheNotesAndOpensTheLock() async {
        let center = TranscriptNotesCenter()
        center.save("mine", for: 1) { _ in }
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "boom"))
        // swiftlint:disable:next trailing_closure
        let ended = generate(1, in: center, with: runner, readNotes: { throw Failed() })
        await fulfillment(of: [ended], timeout: 5)
        XCTAssertEqual(center.generating, [])
        XCTAssertEqual(center.notes[1], "mine")
        XCTAssertNotNil(center.lastError[1])
        XCTAssertNil(center.revision[1])
    }

    /// Handed over while the load waits for an earlier save: the row that
    /// load reads is older than the text on screen.
    func testARowReadBeforeASaveIsIgnored() async {
        let center = TranscriptNotesCenter()
        let gate = Gate()
        center.save("one", for: 1, write: gate.write)
        var version: Int?
        var isLoading = false
        Task {
            isLoading = true
            // Runs on to its wait for the save without giving the turn away.
            version = await center.beginLoad(1)
        }
        await until("the load waits") { isLoading }
        XCTAssertNil(version, "the read must wait for the save on its way")
        center.save("two", for: 1, write: gate.write)
        gate.open()
        gate.open()
        await until("the load goes on") { version != nil }
        await until("the saves landed") { center.unsaved[1] == nil }
        center.loaded("one", for: 1, since: version ?? -1)
        XCTAssertEqual(center.notes[1], "two")
    }

    func testTwoRecordingsLockAndRunApart() async {
        let center = TranscriptNotesCenter()
        let gate = Gate(), runner = generated()
        center.save("mine", for: 1, write: gate.write)
        let first = generate(1, in: center, with: runner)
        XCTAssertEqual(center.generating, [1])
        let second = generate(2, in: center, with: runner)
        await fulfillment(of: [second], timeout: 5)
        XCTAssertEqual(center.generating, [1], "the first still waits for its save")
        XCTAssertEqual(runner.invocations.map(\.last), ["2"])
        gate.open()
        await fulfillment(of: [first], timeout: 5)
        XCTAssertEqual(center.generating, [])
        XCTAssertEqual(runner.invocations.map(\.last), ["2", "1"])
    }

    /// A tab's late flush would land over the notes the run writes.
    func testNothingIsSavedWhileLocked() async {
        let center = TranscriptNotesCenter()
        let gate = Gate(), runner = generated()
        let ended = generate(1, in: center, with: runner)
        gate.open()
        center.save("late", for: 1, write: gate.write)
        await fulfillment(of: [ended], timeout: 5)
        XCTAssertEqual(center.generating, [])
        XCTAssertEqual(gate.written, [])
        XCTAssertEqual(center.notes[1], "# n")
    }

    // MARK: - The owner's own earlier save is not a change made elsewhere

    /// The tab as the pane shows it: its notes and unsaved text come from the
    /// center. Its window is never ordered in.
    private struct OpenTab: View {
        let center: TranscriptNotesCenter
        let draft: RecordingNotesDraft

        var body: some View {
            RecordingNotesTab(
                notesMD: center.notes[1], unsaved: center.unsaved[1], isPrivate: false, onGenerate: {},
                isGenerating: false, generationError: nil, onSave: { _ in }, draft: draft)
        }
    }

    private func settle(_ view: NSView) {
        view.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        view.layoutSubtreeIfNeeded()
    }

    private func load(_ row: String, in center: TranscriptNotesCenter) async {
        let version = await center.beginLoad(1)
        center.loaded(row, for: 1, since: version)
    }

    /// The row holds "old". A save of "a" is on its way when `newest` is
    /// handed over; "a" lands, `newest` fails.
    private func landThenFail(_ newest: String, in center: TranscriptNotesCenter) async {
        let gate = Gate()
        await load("old", in: center)
        center.save("a", for: 1, write: gate.write)
        await until("the earlier save began") { gate.begun == ["a"] }
        center.save(newest, for: 1, write: gate.write)
        gate.open()
        gate.open(fails: true)
        await until("the newest save failed") { center.saveError[1] != nil }
        XCTAssertEqual(gate.written, ["a"])
    }

    private func savedByLeavingANewTab(_ center: TranscriptNotesCenter) -> [String] {
        var saves: [String] = []
        let draft = RecordingNotesDraft(notes: center.notes[1], unsaved: center.unsaved[1])
        draft.leave(isLocked: false) { saves.append($0) }
        return saves
    }

    func testAFailedTextIsSavedAgainOverTheOwnersEarlierSave() async {
        let center = TranscriptNotesCenter()
        await landThenFail("ab", in: center)
        await load("a", in: center)
        XCTAssertEqual(savedByLeavingANewTab(center), ["ab"])
    }

    /// The newest text is the row's first text again.
    func testAFailedUndoIsSavedAgainOverTheOwnersEarlierSave() async {
        let center = TranscriptNotesCenter()
        await landThenFail("old", in: center)
        await load("a", in: center)
        XCTAssertEqual(savedByLeavingANewTab(center), ["old"])
    }

    func testAFailedTextIsNotSavedOverAChangeMadeAfterTheOwnersEarlierSave() async {
        for newest in ["ab", "old"] {
            let center = TranscriptNotesCenter()
            await landThenFail(newest, in: center)
            await load("from elsewhere", in: center)
            XCTAssertEqual(savedByLeavingANewTab(center), [], newest)
            XCTAssertEqual(center.unsaved[1]?.text, newest, "the text stays for the next tab")
        }
    }

    /// The same with the tab open all the time: the earlier save lands under
    /// the newer text, which stays on screen and is saved by leaving.
    func testAnOpenTabKeepsAndSavesTheNewestTextOverTheOwnersEarlierSave() async {
        for (newest, row, saved) in [
            ("ab", "a", ["ab"]), ("old", "a", ["old"]),
            ("ab", "from elsewhere", []), ("old", "from elsewhere", [])
        ] {
            let center = TranscriptNotesCenter()
            let gate = Gate()
            await load("old", in: center)
            let draft = RecordingNotesDraft(notes: "old")
            draft.isEditing = true
            let (window, view) = host(OpenTab(center: center, draft: draft))
            defer { window.close() }

            for text in ["a", newest] {
                draft.text = text
                settle(view)
                draft.flush { center.save($0, for: 1, write: gate.write) }
                await until("the earlier save began") { gate.begun == ["a"] }
            }
            gate.open()
            await until("the earlier save landed") { gate.written == ["a"] }
            settle(view)
            XCTAssertEqual(draft.text, newest, "the earlier save changed the text on screen")
            gate.open(fails: true)
            await until("the newest save failed") { center.saveError[1] != nil }
            await load(row, in: center)
            settle(view)
            XCTAssertEqual(draft.text, newest, "a reload changed the text on screen")

            var saves: [String] = []
            draft.leave(isLocked: false) { saves.append($0) }
            XCTAssertEqual(saves, saved, "\(newest) over \(row)")
        }
    }

    /// Nothing is on its way any more: the open tab follows the row again,
    /// also after an undo, whose save leaves the notes as they were.
    func testAnOpenTabShowsNotesFromElsewhereOnceItsSavesLanded() async {
        let center = TranscriptNotesCenter()
        let gate = Gate()
        await load("old", in: center)
        let draft = RecordingNotesDraft(notes: "old")
        draft.isEditing = true
        let (window, view) = host(OpenTab(center: center, draft: draft))
        defer { window.close() }
        for text in ["a", "old"] {
            draft.text = text
            settle(view)
            draft.flush { center.save($0, for: 1, write: gate.write) }
            await until("the earlier save began") { gate.begun == ["a"] }
        }
        // Both land between two renders.
        gate.open()
        gate.open()
        await until("the saves landed") { center.unsaved[1] == nil }
        XCTAssertEqual(gate.written, ["a", "old"])
        settle(view)
        await load("from elsewhere", in: center)
        settle(view)
        XCTAssertEqual(draft.text, "from elsewhere")
    }

    // MARK: - Two tabs on one recording

    /// A tab with nothing of its own beside the one the owner types in: it
    /// shows the row, whatever the other one has on its way, and leaving it
    /// writes nothing.
    func testASecondTabFollowsTheRowAndSavesNothing() async {
        for (fails, row, shown) in [(false, nil, "ab"), (true, nil, "a"), (true, "X", "X")] as [(Bool, String?, String)] {
            let center = TranscriptNotesCenter()
            let gate = Gate()
            await load("old", in: center)
            let draft = RecordingNotesDraft(notes: "old")
            let (window, view) = host(OpenTab(center: center, draft: draft))
            defer { window.close() }

            center.save("a", for: 1, write: gate.write)
            await until("the earlier save began") { gate.begun == ["a"] }
            center.save("ab", for: 1, write: gate.write)
            settle(view)
            XCTAssertEqual(draft.text, "old", "nothing landed yet")
            gate.open()
            await until("the earlier save landed") { gate.written == ["a"] }
            settle(view)
            gate.open(fails: fails)
            await until("the newest save ended") { center.saveError[1] != nil || center.unsaved[1] == nil }
            if let row { await load(row, in: center) }
            settle(view)

            XCTAssertEqual(draft.text, shown, "fails: \(fails), row: \(row ?? "-")")
            var saves: [String] = []
            draft.leave(isLocked: false) { saves.append($0) }
            XCTAssertEqual(saves, [], "fails: \(fails), row: \(row ?? "-")")
            XCTAssertEqual(center.unsaved[1]?.text, fails ? "ab" : nil)
        }
    }

    /// Both tabs handed text over: the newer one stands. The older tab shows
    /// the row again and does not write its text over the newer one.
    func testTheNewestTextOfTwoTabsWins() async {
        for (fails, shown) in [(true, "old"), (false, "newer")] {
            let center = TranscriptNotesCenter()
            let gate = Gate()
            await load("old", in: center)
            let older = RecordingNotesDraft(notes: "old")
            older.isEditing = true
            let (window, view) = host(OpenTab(center: center, draft: older))
            defer { window.close() }
            older.text = "older"
            settle(view)
            older.flush { center.save($0, for: 1, write: gate.write) }
            gate.open(fails: true)
            await until("the older save failed") { center.saveError[1] != nil }
            settle(view)
            XCTAssertEqual(older.text, "older")

            center.save("newer", for: 1, write: gate.write)
            gate.open(fails: fails)
            await until("the newer save ended") { center.saveError[1] != nil || center.unsaved[1] == nil }
            settle(view)

            XCTAssertEqual(older.text, shown)
            var saves: [String] = []
            older.leave(isLocked: false) { saves.append($0) }
            XCTAssertEqual(saves, [])
            XCTAssertEqual(center.unsaved[1]?.text, fails ? "newer" : nil)
        }
    }

    // MARK: - Text the row holds is not unsaved

    /// Typed and undone, and both saves failed: the row holds the text, so
    /// nothing is left to save, and notes from elsewhere show.
    func testAFailedUndoToTheRowsTextIsNotUnsaved() async {
        let center = TranscriptNotesCenter()
        let gate = Gate(), runner = generated()
        await load("A", in: center)
        center.save("B", for: 1, write: gate.write)
        await until("the earlier save began") { gate.begun == ["B"] }
        center.save("A", for: 1, write: gate.write)
        let ended = generate(1, in: center, with: runner)
        XCTAssertEqual(center.unsaved[1]?.text, "A", "the earlier save can still land")
        gate.open(fails: true)
        gate.open(fails: true)
        await fulfillment(of: [ended], timeout: 5)
        XCTAssertEqual(gate.written, [])
        XCTAssertEqual(runner.invocations.count, 1, "the text is in the row: the run may start")

        let reopened = TranscriptNotesCenter()
        await load("A", in: reopened)
        reopened.save("A", for: 1) { _ in throw Failed() }
        await until("the save ended") { reopened.unsaved[1] == nil }
        XCTAssertNil(reopened.saveError[1])
        await load("X", in: reopened)
        XCTAssertEqual(RecordingNotesDraft(notes: reopened.notes[1], unsaved: reopened.unsaved[1]).text, "X")
    }

    /// Something else wrote the very text that failed.
    func testAFailedTextThatALoadFindsInTheRowIsNotUnsaved() async {
        let center = TranscriptNotesCenter()
        await load("old", in: center)
        center.save("mine", for: 1) { _ in throw Failed() }
        await until("the save failed") { center.saveError[1] != nil }
        await load("other", in: center)
        XCTAssertEqual(center.unsaved[1]?.text, "mine")
        XCTAssertNotNil(center.saveError[1])
        await load("mine", in: center)
        XCTAssertNil(center.unsaved[1])
        XCTAssertNil(center.saveError[1])
    }

    private func host(_ tab: OpenTab) -> (NSWindow, NSView) {
        let view = NSHostingView(rootView: tab)
        view.frame = NSRect(x: 0, y: 0, width: 480, height: 320)
        let window = NSWindow(contentRect: view.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = view
        settle(view)
        return (window, view)
    }
}
