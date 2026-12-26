import AppKit
import Foundation
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// Settings → System → Database's center (spec §5.8, §8.1) over a fake CLI
/// and a fake pasteboard; no real wait, no real pasteboard but a private
/// named one.
@MainActor
final class DatabaseRecoveryCenterTests: XCTestCase {
    private static let phrase = "K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE"

    private final class FakeCLI: RecoveryCLI, @unchecked Sendable {
        var createAnswer: Result<RecoveryCreateAnswer, RecoveryCLIError> = .success(RecoveryCreateAnswer(
            ok: true, phrase: DatabaseRecoveryCenterTests.phrase, createdAt: "2026-12-14T10:00:00Z", replaced: false))
        var forgetAnswer: Result<RecoveryForgetAnswer, RecoveryCLIError> = .success(RecoveryForgetAnswer(ok: true, removed: true))
        /// An error that is not a `RecoveryCLIError` (the system's), thrown
        /// by create and forget in place of their answers.
        var systemError: (any Error)?
        private(set) var creates = 0
        private(set) var forgets = 0
        private(set) var unlocks = 0

        func create() async throws -> RecoveryCreateAnswer {
            creates += 1
            if let systemError { throw systemError }
            return try createAnswer.get()
        }

        func forget() async throws -> RecoveryForgetAnswer {
            forgets += 1
            if let systemError { throw systemError }
            return try forgetAnswer.get()
        }

        func unlock(phrase: String) async throws -> RecoveryUnlockAnswer {
            unlocks += 1
            throw RecoveryCLIError.launch("not in this test")
        }
    }

    private final class FakePasteboard: ConcealedPasteboard {
        private(set) var writes: [String] = []
        private(set) var clears = 0
        var changeCount = 0

        func write(_ string: String) -> Int {
            writes.append(string)
            changeCount += 1
            return changeCount
        }

        func clear() {
            clears += 1
            changeCount += 1
        }
    }

    /// The injected sleep: records its duration and returns at once, after
    /// running `meanwhile` (what the owner does during the two minutes).
    private final class Sleeper: @unchecked Sendable {
        private(set) var durations: [Duration] = []
        var meanwhile: (@MainActor () -> Void)?

        func sleep(_ duration: Duration) async throws {
            durations.append(duration)
            if let meanwhile { await meanwhile() }
        }
    }

    private let cli = FakeCLI()
    private let pasteboard = FakePasteboard()
    private let sleeper = Sleeper()

    private func makeCenter() -> DatabaseRecoveryCenter {
        DatabaseRecoveryCenter(cli: cli, pasteboard: pasteboard) { [sleeper] in try await sleeper.sleep($0) }
    }

    private func createdCenter() async -> DatabaseRecoveryCenter {
        let center = makeCenter()
        center.open(replacing: false)
        center.create()
        XCTAssertEqual(center.state, .working)
        await center.creating?.value
        return center
    }

    /// Closing the sheet (Settings or its window going away) keeps the
    /// phrase in the center; reopening shows it again.
    func testPhraseSurvivesSheetClose() async {
        let center = await createdCenter()
        XCTAssertEqual(center.state, .phrase(Self.phrase))
        center.close()
        XCTAssertEqual(center.state, .phrase(Self.phrase))
        center.open(replacing: true)
        XCTAssertEqual(center.state, .phrase(Self.phrase), "reopening shows the same phrase")
        XCTAssertEqual(cli.creates, 1, "no second create")
    }

    func testDoneDropsPhrase() async {
        let center = await createdCenter()
        center.acknowledge()
        XCTAssertEqual(center.state, .closed)
        center.copyPhrase()
        XCTAssertTrue(pasteboard.writes.isEmpty, "nothing left to copy after Done")
        center.open(replacing: true)
        XCTAssertEqual(center.state, .intro(replacing: true))
    }

    func testCopyIsConcealedAndClearedIfUnchanged() async throws {
        let center = await createdCenter()
        center.copyPhrase()
        XCTAssertEqual(pasteboard.writes, [Self.phrase])
        await center.pendingClear?.value
        XCTAssertEqual(sleeper.durations, [.seconds(120)])
        XCTAssertEqual(pasteboard.clears, 1, "still ours after two minutes: cleared")

        // The owner copied something else meanwhile: theirs stays.
        sleeper.meanwhile = { [pasteboard] in pasteboard.changeCount += 1 }
        center.copyPhrase()
        await center.pendingClear?.value
        XCTAssertEqual(sleeper.durations, [.seconds(120), .seconds(120)])
        XCTAssertEqual(pasteboard.clears, 1, "someone else's copy is not cleared")

        // A cancelled wait never clears.
        sleeper.meanwhile = nil
        let cancelled = DatabaseRecoveryCenter(cli: cli, pasteboard: pasteboard) { _ in throw CancellationError() }
        cancelled.open(replacing: false)
        cancelled.create()
        await cancelled.creating?.value
        cancelled.copyPhrase()
        await cancelled.pendingClear?.value
        XCTAssertEqual(pasteboard.clears, 1)
    }

    /// Settings re-reads its lines when a create or a forget finishes, on a
    /// counter: the working and phrase steps alone do not bump it.
    func testRevisionBumpsWhenACreateOrForgetFinishes() async {
        let center = makeCenter()
        center.open(replacing: false)
        XCTAssertEqual(center.revision, 0)
        center.create()
        XCTAssertEqual(center.revision, 0, "working")
        await center.creating?.value
        XCTAssertEqual(center.revision, 1, "the file was written")
        center.acknowledge()
        XCTAssertEqual(center.revision, 1)
        try? await center.forget()
        XCTAssertEqual(center.revision, 2)
        cli.forgetAnswer = .failure(.launch("no"))
        try? await center.forget()
        XCTAssertEqual(center.revision, 3, "a refused forget re-reads too")
    }

    /// Quitting clears a copy still on the pasteboard, once.
    func testQuitClearsAnUnchangedCopy() async {
        let center = await createdCenter()
        center.copyPhrase()
        center.clearCopyNow()
        XCTAssertEqual(pasteboard.clears, 1)
        center.clearCopyNow()
        XCTAssertEqual(pasteboard.clears, 1, "nothing left to clear")
        await center.pendingClear?.value
        XCTAssertEqual(pasteboard.clears, 1, "the timer finds it gone")
    }

    /// Quitting leaves what the owner copied after the phrase.
    func testQuitKeepsALaterCopy() async {
        let center = await createdCenter()
        center.copyPhrase()
        pasteboard.changeCount += 1
        center.clearCopyNow()
        XCTAssertEqual(pasteboard.clears, 0)
        let fresh = makeCenter()
        fresh.clearCopyNow()
        XCTAssertEqual(pasteboard.clears, 0, "no Copy, nothing to clear")
    }

    /// A second Copy owns the clear: the first one's timer leaves it.
    func testSecondCopyOwnsTheClear() async {
        sleeper.meanwhile = nil
        let center = await createdCenter()
        center.copyPhrase()
        let first = center.pendingClear
        center.copyPhrase()
        await first?.value
        await center.pendingClear?.value
        XCTAssertEqual(pasteboard.writes.count, 2)
        XCTAssertEqual(pasteboard.clears, 1, "cleared once, by the second Copy's timer")
    }

    /// The app's pasteboard writes the concealed marker beside the text, and
    /// clears. A private named pasteboard, never the owner's.
    func testGeneralPasteboardMarksTheCopyConcealed() throws {
        let board = NSPasteboard(name: NSPasteboard.Name("watchtower-test-\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        let concealed = GeneralConcealedPasteboard(board: board)
        let count = concealed.write(Self.phrase)
        XCTAssertEqual(count, board.changeCount)
        XCTAssertEqual(board.string(forType: .string), Self.phrase)
        XCTAssertTrue(board.types?.contains(GeneralConcealedPasteboard.concealedType) ?? false)
        concealed.clear()
        XCTAssertNil(board.string(forType: .string))
        XCTAssertNotEqual(concealed.changeCount, count)
    }

    func testForgetErrorSurfaces() async {
        let sentence = "Another Watchtower process is changing the database key. Try again in a moment."
        cli.forgetAnswer = .failure(.answer(RecoveryErrorAnswer(error: .busy, message: sentence)))
        let center = makeCenter()
        do {
            try await center.forget()
            XCTFail("forget should have thrown")
        } catch let error as RecoveryCLIError {
            XCTAssertEqual(error.message, sentence)
        } catch {
            XCTFail("unexpected \(error)")
        }
        XCTAssertEqual(cli.forgets, 1)
        XCTAssertEqual(center.state, .closed)

        cli.forgetAnswer = .success(RecoveryForgetAnswer(ok: true, removed: true))
        try? await center.forget()
        XCTAssertEqual(cli.forgets, 2)
    }

    /// Forget's progress and refusal live in the center: no view needs to
    /// stay to hear the answer, and the next Settings shows it.
    func testForgetStateSurvivesTheView() async {
        let sentence = "Another Watchtower process is changing the database key. Try again in a moment."
        cli.forgetAnswer = .failure(.answer(RecoveryErrorAnswer(error: .busy, message: sentence)))
        let center = makeCenter()
        center.startForget()
        XCTAssertTrue(center.isForgetting)
        center.startForget()
        await center.forgetting?.value
        XCTAssertEqual(cli.forgets, 1, "one forget at a time")
        XCTAssertFalse(center.isForgetting)
        XCTAssertEqual(center.forgetError, sentence)
        center.dismissForgetError()
        XCTAssertNil(center.forgetError)

        cli.forgetAnswer = .success(RecoveryForgetAnswer(ok: true, removed: true))
        center.startForget()
        await center.forgetting?.value
        XCTAssertNil(center.forgetError)
        XCTAssertEqual(cli.forgets, 2)
    }

    /// Create and forget never overlap: each is refused while the other
    /// runs, in the center itself.
    func testCreateAndForgetNeverOverlap() async {
        let center = makeCenter()
        center.open(replacing: true)
        center.create()
        XCTAssertEqual(center.state, .working)
        center.startForget()
        XCTAssertFalse(center.isForgetting, "no forget while a create runs")
        XCTAssertNil(center.forgetting)
        await center.creating?.value
        XCTAssertEqual(cli.forgets, 0)

        center.acknowledge()
        center.startForget()
        XCTAssertTrue(center.isForgetting)
        center.open(replacing: false)
        center.create()
        XCTAssertEqual(center.state, .intro(replacing: false), "no create while a forget runs")
        await center.forgetting?.value
        XCTAssertEqual(cli.creates, 1)
        XCTAssertEqual(cli.forgets, 1)
    }

    /// A refused create shows the CLI's sentence; Close returns to nothing.
    func testCreateErrorShowsTheSentence() async {
        cli.createAnswer = .failure(.answer(RecoveryErrorAnswer(error: .keychain, message: "Keychain sentence.")))
        let center = await createdCenter()
        XCTAssertEqual(center.state, .error("Keychain sentence."))
        center.close()
        XCTAssertEqual(center.state, .closed)
        XCTAssertEqual(cli.unlocks, 0)
    }

    /// The command cannot run (O16, m9): the Prepare sheet's error and the
    /// Forget error wrap the system's reason in one sentence, its own
    /// closing period dropped.
    func testLaunchFailureSentenceWrapsReason() async {
        cli.systemError = NSError(domain: NSCocoaErrorDomain, code: NSFileReadNoPermissionError,
                                  userInfo: [NSLocalizedDescriptionKey: "The file couldn't be opened."])
        let sentence = "Watchtower couldn't run its watchtower command: The file couldn't be opened."
        let center = await createdCenter()
        XCTAssertEqual(center.state, .error(sentence))

        center.close()
        center.startForget()
        await center.forgetting?.value
        XCTAssertEqual(center.forgetError, sentence)
        XCTAssertEqual(DatabaseKeyCopy.recoveryCLIFailed(reason: "it was not found"), DatabaseKeyCopy.recoveryCLINotFound)
    }

    /// Create runs only from the intro, once.
    func testCreateOnlyFromTheIntro() async {
        let center = makeCenter()
        center.create()
        XCTAssertNil(center.creating)
        XCTAssertEqual(cli.creates, 0)
        center.open(replacing: false)
        center.create()
        center.create()
        await center.creating?.value
        XCTAssertEqual(cli.creates, 1)
    }

    // MARK: - Save Recovery File…

    func testSaveFileCopiesToThePickedPlaceAndKeepsItsRefusal() {
        let center = DatabaseRecoveryCenter(cli: FakeCLI(), pasteboard: FakePasteboard())
        let target = URL(fileURLWithPath: "/tmp/dbkey.recovery")
        var saved: [URL] = []
        center.saveFile = { saved.append($0) }
        center.pickDestination = { nil }
        center.saveRecoveryFile()
        XCTAssertTrue(saved.isEmpty, "Cancel saves nothing")

        center.pickDestination = { target }
        center.saveFile = { _ in throw DatabaseRecoveryFile.TransferError.unwritable("the disk is full") }
        center.saveRecoveryFile()
        XCTAssertEqual(center.saveFileError, "Watchtower couldn't save the recovery file: the disk is full")

        center.saveFile = { saved.append($0) }
        center.saveRecoveryFile()
        XCTAssertEqual(saved, [target])
        XCTAssertNil(center.saveFileError)
    }
}
