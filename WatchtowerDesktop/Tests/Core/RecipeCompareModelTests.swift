import XCTest
@testable import WatchtowerCore

@MainActor
final class RecipeCompareModelTests: XCTestCase {
    /// The two calls the panel makes: what they answer and what they got.
    @MainActor
    private final class Calls {
        var comparisons: [Result<RecipeComparison, Error>] = []
        private(set) var reads = 0
        private(set) var choices: [PushChoice] = []
        /// What the next choice fails with; nil = Go takes it.
        var refusal: String?
        /// Set: a choice waits here until the test lets it go.
        var holdsChoices = false
        private var held: CheckedContinuation<Void, Never>?
        private var arrival: CheckedContinuation<Void, Never>?
        private var pressEnded = false

        func read() throws -> RecipeComparison {
            reads += 1
            return try comparisons.count > 1 ? comparisons.removeFirst().get() : XCTUnwrap(comparisons.first).get()
        }

        func resolve(_ choice: PushChoice) async -> String? {
            choices.append(choice)
            if holdsChoices {
                await withCheckedContinuation { continuation in
                    held = continuation
                    arrival?.resume()
                    arrival = nil
                }
            }
            return refusal
        }

        /// Runs a press up to its choice. One that ends without making it
        /// fails the test here instead of being waited for.
        func hold(_ press: @escaping () async -> Bool) async -> Task<Bool, Never> {
            holdsChoices = true
            let task = Task {
                let taken = await press()
                pressEnded = true
                arrival?.resume()
                arrival = nil
                return taken
            }
            if held == nil, !pressEnded {
                await withCheckedContinuation { arrival = $0 }
            }
            XCTAssertNotNil(held, "the press made no choice")
            return task
        }

        func letGo() {
            held?.resume()
            held = nil
        }
    }

    private let calls = Calls()

    private func comparison(
        main: String? = "name: Triage\nschedule: weekdays 08:00",
        mine: String? = "name: Triage\nschedule: weekdays 09:00",
        blob: String = "abc123",
        generation: Int64 = 4
    ) throws -> RecipeComparison {
        var object: [String: Any] = ["main_blob": blob, "generation": generation]
        object["main_text"] = main
        object["mine_text"] = mine
        return try JSONDecoder().decode(RecipeComparison.self, from: JSONSerialization.data(withJSONObject: object))
    }

    private func status(_ state: String = "conflict", generation: Int64 = 4) throws -> RecipeGitStatus {
        let json = #"{"path":"/w/triage.md","state":"\#(state)","generation":\#(generation)}"#
        return try JSONDecoder().decode(RecipeGitStatus.self, from: Data(json.utf8))
    }

    private func model() -> RecipeCompareModel {
        let calls = calls
        return RecipeCompareModel(read: { try await calls.read() }, resolve: { await calls.resolve($0) })
    }

    private func loaded(_ first: RecipeComparison? = nil) async throws -> RecipeCompareModel {
        calls.comparisons = [.success(try first ?? comparison())]
        let model = model()
        await model.load()
        return model
    }

    func testKeepMinePassesTheBlobOnScreen() async throws {
        let model = try await loaded()
        XCTAssertEqual(model.state, .ready(try comparison()))
        calls.comparisons = [.success(try comparison(blob: "later", generation: 9))]
        let taken = await model.keepMine()
        XCTAssertTrue(taken)
        XCTAssertEqual(calls.choices, [.keepMine(mainBlob: "abc123", generation: 4)])
        XCTAssertEqual(calls.reads, 1, "the choice is about what is on screen")
    }

    func testTakeMain() async throws {
        let model = try await loaded()
        let taken = await model.takeMain()
        XCTAssertTrue(taken)
        XCTAssertEqual(calls.choices, [.takeMain(mainBlob: "abc123", generation: 4)])
    }

    func testDeletedHereShowsDeleted() async throws {
        let shown = try comparison(mine: nil)
        let columns = RecipeCompareModel.columns(shown, mainBranch: "main")
        XCTAssertEqual(columns.map(\.title), ["On main", "On this Mac"])
        XCTAssertEqual(columns.first?.lines, [.removed("name: Triage"), .removed("schedule: weekdays 08:00")])
        XCTAssertEqual(columns.count, 2)
        XCTAssertNil(columns.last?.lines)
        XCTAssertEqual(RecipeCompareModel.Column.deletedText, "Deleted")
        let model = try await loaded(shown)
        _ = await model.keepMine()
        XCTAssertEqual(calls.choices, [.keepMine(mainBlob: "abc123", generation: 4)])
    }

    func testDeletedOnMainShowsDeleted() async throws {
        let shown = try comparison(main: nil, blob: "")
        let columns = RecipeCompareModel.columns(shown, mainBranch: "trunk")
        XCTAssertEqual(columns.map(\.title), ["On trunk", "On this Mac"])
        XCTAssertEqual(columns.count, 2)
        XCTAssertNil(columns.first?.lines)
        XCTAssertEqual(columns.last?.lines, [.added("name: Triage"), .added("schedule: weekdays 09:00")])
        let model = try await loaded(shown)
        _ = await model.takeMain()
        XCTAssertEqual(calls.choices, [.takeMain(mainBlob: "", generation: 4)], "no file on main is still passed")
    }

    func testBothTextsMarkWhatDiffers() throws {
        let columns = RecipeCompareModel.columns(try comparison(), mainBranch: "main")
        XCTAssertEqual(columns.map(\.lines), [
            [.same("name: Triage"), .removed("schedule: weekdays 08:00")],
            [.same("name: Triage"), .added("schedule: weekdays 09:00")]
        ])
    }

    func testAFailedLoadShowsGosMessage() async throws {
        let message = "main's version is not on this Mac: run git fetch origin"
        calls.comparisons = [.failure(CLIRunnerError.nonZeroExit(code: 1, stderr: message))]
        let model = model()
        await model.load()
        XCTAssertEqual(model.state, .failed(message))
        let taken = await model.keepMine()
        XCTAssertFalse(taken)
        XCTAssertEqual(calls.choices, [], "nothing is chosen without the texts")

        calls.comparisons = [.success(try comparison())]
        await model.load()
        XCTAssertEqual(model.state, .ready(try comparison()))
    }

    func testAFailedChoiceKeepsThePanelOpenWithTheError() async throws {
        let model = try await loaded()
        calls.refusal = "main changed again: compare once more"
        let taken = await model.keepMine()
        XCTAssertFalse(taken)
        XCTAssertEqual(model.error, "main changed again: compare once more")
        XCTAssertEqual(model.state, .ready(try comparison()))
        XCTAssertFalse(model.isSettled)
        XCTAssertFalse(model.isChoosing)

        calls.comparisons = [.success(try comparison(blob: "later"))]
        await model.load()
        XCTAssertNil(model.error, "it was about the text before")
        XCTAssertEqual(model.state, .ready(try comparison(blob: "later")))
    }

    func testSecondPressIsIgnoredWhileTheFirstRuns() async throws {
        let model = try await loaded()
        let first = await calls.hold { await model.keepMine() }
        XCTAssertTrue(model.isChoosing)
        calls.holdsChoices = false
        let second = await model.takeMain()
        XCTAssertFalse(second)
        calls.letGo()
        let taken = await first.value
        XCTAssertTrue(taken)
        XCTAssertEqual(calls.choices, [.keepMine(mainBlob: "abc123", generation: 4)])
    }

    func testClosingChangesNothing() async throws {
        var model: RecipeCompareModel? = try await loaded()
        XCTAssertEqual(model?.state, .ready(try comparison()))
        model = nil
        XCTAssertEqual(calls.choices, [])
    }

    func testSettledElsewhereCloses() async throws {
        for gone in [try status("pushed"), try status("pending"), nil] {
            let model = try await loaded()
            await model.follow(try status(), isAnswer: true)
            XCTAssertFalse(model.isSettled, "still in conflict")
            await model.follow(gone, isAnswer: true)
            XCTAssertTrue(model.isSettled, "\(gone?.state.rawValue ?? "no such recipe")")
        }
    }

    func testAFailedOrMissingReadDoesNotClose() async throws {
        let model = try await loaded()
        await model.follow(nil, isAnswer: false)
        await model.follow(try status("pushed"), isAnswer: false)
        XCTAssertFalse(model.isSettled)
    }

    func testAChangedConflictLoadsTheTextsAgain() async throws {
        let model = try await loaded()
        let newer = try comparison(mine: "name: Triage", blob: "later", generation: 5)
        calls.comparisons = [.success(newer)]
        await model.follow(try status(generation: 4), isAnswer: true)
        XCTAssertEqual(calls.reads, 1, "the same conflict")
        await model.follow(try status(generation: 5), isAnswer: true)
        XCTAssertEqual(model.state, .ready(newer))
        XCTAssertEqual(calls.reads, 2)
    }

    /// The statuses showed a newer save while the older texts were on their
    /// way.
    func testTextsOlderThanTheStatusAreReadAgain() async throws {
        let newer = try comparison(blob: "later", generation: 5)
        calls.comparisons = [.success(try comparison()), .success(newer)]
        let model = model()
        await model.follow(try status(generation: 5), isAnswer: true)
        await model.load()
        XCTAssertEqual(model.state, .ready(newer))
        XCTAssertEqual(calls.reads, 2)
    }

    func testARunningPressKeepsItsTexts() async throws {
        let model = try await loaded()
        calls.refusal = "main changed again: compare once more"
        let first = await calls.hold { await model.keepMine() }
        calls.comparisons = [.success(try comparison(blob: "later", generation: 5))]
        await model.follow(try status(generation: 5), isAnswer: true)
        XCTAssertEqual(model.state, .ready(try comparison()))
        calls.letGo()
        _ = await first.value
        XCTAssertEqual(calls.reads, 1)
        XCTAssertEqual(model.error, "main changed again: compare once more")
    }

    func testAnAppearingPanelDoesNotReadTwice() async throws {
        let model = try await loaded()
        await model.loadIfNeeded()
        XCTAssertEqual(calls.reads, 1)
    }
}
