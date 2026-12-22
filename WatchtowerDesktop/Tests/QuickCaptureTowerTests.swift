@testable import WatchtowerDesktop
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest

/// Quick Capture's one write, `ideas.create` through the tower: Go writes
/// the idea, the Mac only sends what the window shows.
@MainActor
final class QuickCaptureTowerTests: XCTestCase {
    func testTheWholeTextIsTheBody() async {
        let vm = makeModel(text: "\nShip a weekly digest\n\nfor every team \n")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":5}"#))

        await save(vm, tower)

        XCTAssertEqual(sent(tower), [["idea", "Ship a weekly digest", "\nShip a weekly digest\n\nfor every team \n"]])
        XCTAssertEqual(vm.state, .saved)
        XCTAssertEqual(vm.savedIdeaID, 5)
        XCTAssertNil(vm.error)
    }

    /// Resigning the editor commits text still being composed; what arrives
    /// by the next main-loop turn is saved too.
    func testSaveReadsTheTextAfterEditingEnds() async {
        let vm = makeModel(text: "Buy milk")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":5}"#))

        await vm.save(tower: tower, endEditing: { vm.text += " and" }, nextTurn: { vm.text += " last" })

        XCTAssertEqual(sent(tower), [["idea", "Buy milk and last", "Buy milk and last"]])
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

        await vm.save(tower: nil, endEditing: {}, nextTurn: {})

        XCTAssertEqual(vm.error, "Failed to save idea: \(TowerText.daemonDown)")
        XCTAssertEqual(vm.text, "ship the weekly digest")
        XCTAssertEqual(vm.state, .editing)
    }

    func testASecondSaveWhileSavingIsIgnored() async {
        let vm = makeModel(text: "saved while the daemon writes")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":9}"#))
        let (gate, open) = AsyncStream<Void>.makeStream()
        tower.onOK = { _, _ in for await _ in gate { return } }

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

    /// Save was pressed first, so closing in the turn before the text is
    /// read loses nothing.
    func testClosingRightAfterSaveStillSavesTheText() async {
        let vm = makeModel(text: "ship the weekly digest")
        let tower = FakeScreenTower()

        await vm.save(tower: tower, endEditing: {}, nextTurn: { vm.closed() })

        XCTAssertEqual(sent(tower), [["idea", "ship the weekly digest", "ship the weekly digest"]])
    }

    // MARK: - Helpers

    private func makeModel(text: String) -> QuickCaptureViewModel {
        let vm = QuickCaptureViewModel(preference: { nil }, startDictation: { false })
        vm.opened()
        vm.text = text
        return vm
    }

    private func save(_ vm: QuickCaptureViewModel, _ tower: FakeScreenTower) async {
        await vm.save(tower: tower, endEditing: {}, nextTurn: {})
    }

    /// The `ideas.create` calls, as [kind, title, essence].
    private func sent(_ tower: FakeScreenTower) -> [[String]] {
        tower.calls(.ideasCreate).map { call in
            ["kind", "title", "essence"].map { call.params[$0] as? String ?? "" }
        }
    }
}
