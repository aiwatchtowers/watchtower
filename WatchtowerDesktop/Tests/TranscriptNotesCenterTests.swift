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
        private(set) var written: [String] = []

        init() { (stream, continuation) = AsyncStream<Bool>.makeStream() }

        func open(fails: Bool = false) { continuation.yield(!fails) }

        func write(_ text: String) async throws {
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
}
