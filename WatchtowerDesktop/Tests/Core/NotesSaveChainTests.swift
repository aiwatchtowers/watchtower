import XCTest
@testable import WatchtowerCore

/// Board #590: a recording pane's notes saves run in order, and a queued
/// draft overtaken by a newer one of the same recording is skipped.
@MainActor
final class NotesSaveChainTests: XCTestCase {
    /// Runs one save the way `RecordingDetailView.saveNotes` does; `hold`
    /// keeps the write open until the test releases it, `started` reports
    /// that the write began.
    private func save(
        _ chain: NotesSaveChain,
        recording: Int64,
        draft: String,
        hold: Task<Void, Never>? = nil,
        started: (@MainActor () -> Void)? = nil,
        written: @escaping @MainActor (String) -> Void
    ) {
        let (previous, ticket) = chain.enqueue(recording)
        chain.last = Task {
            _ = await previous?.value
            guard chain.isNewest(ticket, for: recording) else { return true }
            started?()
            await hold?.value
            written(draft)
            return true
        }
    }

    func testOnlyTheNewestQueuedDraftIsWrittenAndInOrder() async {
        let chain = NotesSaveChain()
        var written: [String] = []
        let (gate, open) = AsyncStream<Void>.makeStream()
        let held = Task { for await _ in gate { return } }
        var firstStarted = false

        let markStarted: @MainActor () -> Void = { firstStarted = true }
        save(chain, recording: 7, draft: "first", hold: held, started: markStarted) { written.append($0) }
        // The first save is writing (held) before the next two queue.
        while !firstStarted { await Task.yield() }
        save(chain, recording: 7, draft: "second") { written.append($0) }
        save(chain, recording: 7, draft: "third") { written.append($0) }
        open.yield()
        await chain.last?.value

        XCTAssertEqual(written, ["first", "third"], "the overtaken queued draft is skipped, the newest lands last")
    }

    /// One pane shows several recordings in turn: another recording's save
    /// never makes this recording's draft skip.
    func testAnotherRecordingsSaveNeverSkipsThisOne() async {
        let chain = NotesSaveChain()
        var written: [String] = []

        save(chain, recording: 7, draft: "seven") { written.append($0) }
        save(chain, recording: 8, draft: "eight") { written.append($0) }
        await chain.last?.value

        XCTAssertEqual(written, ["seven", "eight"])
    }

    /// A run waits for the save of its own recording, and only a failure
    /// that is still that recording's newest save is dropped.
    func testEachRecordingHasItsOwnLastSave() async {
        let chain = NotesSaveChain()
        let (_, failed) = chain.enqueue(7)
        chain.last = Task { false }
        let (_, landed) = chain.enqueue(8)
        chain.last = Task { true }

        let seven = await chain.save(for: 7)?.value
        let eight = await chain.save(for: 8)?.value
        XCTAssertEqual(seven, false)
        XCTAssertEqual(eight, true)
        XCTAssertNil(chain.save(for: 9))

        chain.dropFailed(failed, for: 7)
        XCTAssertNil(chain.save(for: 7), "nothing is left to wait for")
        _ = chain.enqueue(8)
        chain.last = Task { true }
        chain.dropFailed(landed, for: 8)
        XCTAssertNotNil(chain.save(for: 8), "a newer save took its place")
    }
}
