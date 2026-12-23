@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest

/// Quick Capture's one write, `ideas.create` through the tower: Go writes
/// the idea, the Mac only sends what the window shows.
@MainActor
final class QuickCaptureTowerTests: XCTestCase {
    func testTheWholeTextIsTheBody() async throws {
        let (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: dbPath) }
        let vm = makeModel(text: "\nShip a weekly digest\n\nfor every team \n")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":5}"#))

        await save(vm, tower)

        XCTAssertEqual(sent(tower), [["idea", "Ship a weekly digest", "\nShip a weekly digest\n\nfor every team \n"]])
        XCTAssertEqual(vm.state, .saved)
        XCTAssertEqual(vm.savedIdeaID, 5)
        XCTAssertNil(vm.error)
        let ideas = try await dbManager.dbPool.read { try IdeaQueries.fetchList($0, kind: nil, limit: 10) }
        XCTAssertTrue(ideas.isEmpty, "Go writes the idea; the Mac writes nothing")
    }

    /// The press takes the text: what macOS types after it is not added, and
    /// a failure shows what Save tried to send.
    func testTextThatArrivesAfterThePressIsNotSaved() async throws {
        let vm = makeModel(text: "Buy milk")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .failed(TowerText.daemonDown))

        let draft = try XCTUnwrap(vm.startSaving())
        vm.text += "milk"
        await vm.send(draft, through: tower)

        XCTAssertEqual(sent(tower), [["idea", "Buy milk", "Buy milk"]])
        XCTAssertEqual(vm.text, "Buy milk")
    }

    func testEmptyTextIsNotSaved() async {
        let vm = makeModel(text: "  \n")
        let tower = FakeScreenTower()

        await save(vm, tower)

        XCTAssertEqual(vm.error, "Nothing to save.")
        XCTAssertEqual(vm.state, .editing)
        XCTAssertNil(vm.savedIdeaID)
        XCTAssertTrue(tower.calls.isEmpty)
    }

    func testARefusalShowsTheSentenceAndASaveAfterItWorks() async {
        let vm = makeModel(text: "ship the weekly digest")
        let tower = FakeScreenTower()
        let sentence = "Couldn't save the idea: the database is busy."
        tower.next(.ideasCreate, .refused(sentence))
        tower.next(.ideasCreate, .ok(#"{"id":4}"#))

        await save(vm, tower)
        XCTAssertEqual(vm.error, "Failed to save idea: \(sentence)")
        XCTAssertEqual(vm.state, .editing)
        XCTAssertNil(vm.savedIdeaID)

        await save(vm, tower)
        XCTAssertNil(vm.error)
        XCTAssertEqual(vm.savedIdeaID, 4)
    }

    func testAFailedSaveKeepsTheTextAndARetryMakesOneIdea() async {
        let vm = makeModel(text: "ship the weekly digest")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .failed(TowerText.daemonDown))
        tower.next(.ideasCreate, .ok(#"{"id":4}"#))

        await save(vm, tower)
        XCTAssertEqual(vm.text, "ship the weekly digest")
        XCTAssertEqual(vm.state, .editing)
        XCTAssertNotNil(vm.error)

        await save(vm, tower)
        let ids = tower.calls(.ideasCreate).map(\.requestID)
        XCTAssertEqual(ids.count, 2)
        XCTAssertEqual(ids.first, ids.last, "Save again re-sends the same request_id: one idea, never two")
        XCTAssertEqual(vm.savedIdeaID, 4)
    }

    func testNoTowerKeepsTheText() async {
        let vm = makeModel(text: "ship the weekly digest")

        await save(vm, nil)

        XCTAssertEqual(vm.error, "Failed to save idea: \(TowerText.daemonDown)")
        XCTAssertEqual(vm.text, "ship the weekly digest")
        XCTAssertEqual(vm.state, .editing)
    }

    func testASecondSaveWhileSavingIsIgnored() async {
        let vm = makeModel(text: "saved while the daemon writes")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":9}"#))
        let (gate, open) = AsyncStream<Void>.makeStream()
        // Only the first call waits: a second one, if it is ever sent, must fail the test and not hang it.
        tower.onOK = { [weak tower] _, _ in
            guard tower?.calls.count == 1 else { return }
            for await _ in gate { return }
        }

        let first = Task { await save(vm, tower) }
        await untilObserved { vm.state == .saving }
        await save(vm, tower)
        XCTAssertNil(vm.savedIdeaID, "nothing landed before the answer")
        open.yield()
        await first.value

        XCTAssertEqual(vm.savedIdeaID, 9)
        XCTAssertEqual(tower.calls(.ideasCreate).count, 1)
    }

    func testAQueuedCreateShowsTheHubLine() async {
        let vm = makeModel(text: "queued")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":0,"pending_action":12}"#))

        await save(vm, tower)

        XCTAssertEqual(vm.state, .saved)
        XCTAssertEqual(vm.savedIdeaID, 0, "the idea gets its id on the hub")
        XCTAssertNil(vm.error)
    }

    /// The window was closed and opened again while the daemon wrote: the
    /// late answer belongs to the closed one.
    func testALateAnswerLeavesTheNextOpeningAlone() async {
        let vm = makeModel(text: "first thought")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":9}"#))
        let (gate, open) = AsyncStream<Void>.makeStream()
        tower.onOK = { _, _ in for await _ in gate { return } }

        let first = Task { await save(vm, tower) }
        await untilObserved { vm.state == .saving }
        vm.closed()
        vm.opened()
        vm.text = "second thought"
        open.yield()
        await first.value

        XCTAssertEqual(vm.state, .editing)
        XCTAssertEqual(vm.text, "second thought")
        XCTAssertNil(vm.savedIdeaID)
    }

    /// Save was pressed first, so closing before the send loses nothing.
    func testClosingRightAfterThePressStillSavesTheText() async throws {
        let vm = makeModel(text: "ship the weekly digest")
        let tower = FakeScreenTower()

        let draft = try XCTUnwrap(vm.startSaving())
        vm.closed()
        await vm.send(draft, through: tower)

        XCTAssertEqual(sent(tower), [["idea", "ship the weekly digest", "ship the weekly digest"]])
        XCTAssertNil(vm.savedIdeaID, "the answer belongs to the closed window")
    }

    // MARK: - Helpers

    private func makeModel(text: String) -> QuickCaptureViewModel {
        let vm = QuickCaptureViewModel(preference: { nil }, startDictation: { false })
        vm.opened()
        vm.text = text
        return vm
    }

    private func save(_ vm: QuickCaptureViewModel, _ tower: FakeScreenTower?) async {
        if let draft = vm.startSaving() { await vm.send(draft, through: tower) }
    }

    /// The `ideas.create` calls, as [kind, title, essence].
    private func sent(_ tower: FakeScreenTower) -> [[String]] {
        tower.calls(.ideasCreate).map { call in
            ["kind", "title", "essence"].map { call.params[$0] as? String ?? "" }
        }
    }
}
