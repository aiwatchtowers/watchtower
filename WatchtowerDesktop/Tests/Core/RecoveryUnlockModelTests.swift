import Foundation
import XCTest
@testable import WatchtowerCore

/// The Enter recovery phrase sheet's model (spec §5.8, §8.1) over a fake CLI.
@MainActor
final class RecoveryUnlockModelTests: XCTestCase {
    private static let phrase = "AUHV-H5QP-4E3D-6A3Q-SFMN-KP7N"
    private static let normalized = "AUHVH5QP4E3D6A3QSFMNKP7N"

    /// Records every call; answers `unlock` from a script.
    private final class FakeCLI: RecoveryCLI, @unchecked Sendable {
        var unlockAnswers: [Result<RecoveryUnlockAnswer, RecoveryCLIError>] = []
        private(set) var unlockPhrases: [String] = []
        private(set) var otherCalls = 0

        func create() async throws -> RecoveryCreateAnswer {
            otherCalls += 1
            throw RecoveryCLIError.launch("not in this test")
        }

        func forget() async throws -> RecoveryForgetAnswer {
            otherCalls += 1
            throw RecoveryCLIError.launch("not in this test")
        }

        func unlock(phrase: String) async throws -> RecoveryUnlockAnswer {
            unlockPhrases.append(phrase)
            return try unlockAnswers.removeFirst().get()
        }
    }

    private var cli = FakeCLI()
    private var closes: [RecoveryUnlockModel.Close] = []

    private func makeModel() -> RecoveryUnlockModel {
        RecoveryUnlockModel(cli: cli) { [weak self] in self?.closes.append($0) }
    }

    private static func refusal(_ code: RecoveryErrorCode) -> RecoveryCLIError {
        .answer(RecoveryErrorAnswer(error: code, message: "sentence for \(code.rawValue)"))
    }

    func testUnlockDisabledUntilThePhraseNormalizes() async {
        let model = makeModel()
        XCTAssertFalse(model.canUnlock)
        model.edit("auhv h5qp 4e3d 6a3q sfmn kp7")
        XCTAssertFalse(model.canUnlock, "23 characters")
        model.edit("auhv h5qp 4e3d 6a3q sfmn kp70")
        XCTAssertFalse(model.canUnlock, "0 is not base32")
        await model.unlock()
        XCTAssertTrue(cli.unlockPhrases.isEmpty, "Unlock off: the CLI never ran")

        model.edit("auhv h5qp 4e3d 6a3q sfmn kp7n")
        XCTAssertEqual(model.text, Self.phrase, "grouped as it is typed")
        XCTAssertTrue(model.canUnlock)
    }

    /// The phrase reaches the CLI only through `unlock(phrase:)`, once.
    func testThePhraseReachesTheCLIOnlyThroughUnlock() async {
        cli.unlockAnswers = [.success(RecoveryUnlockAnswer(ok: true, alreadyUnlocked: false))]
        let model = makeModel()
        model.edit(Self.phrase.lowercased())
        await model.unlock()
        XCTAssertEqual(cli.unlockPhrases, [Self.normalized])
        XCTAssertEqual(cli.otherCalls, 0)
    }

    func testWrongPhraseKeepsTheTextAndShowsTheSentence() async {
        cli.unlockAnswers = [.failure(Self.refusal(.wrongPhrase))]
        let model = makeModel()
        model.edit(Self.phrase)
        await model.unlock()
        XCTAssertEqual(model.phase, .entry)
        XCTAssertEqual(model.text, Self.phrase)
        XCTAssertEqual(model.errorLine, "sentence for wrong_phrase")
        XCTAssertTrue(model.canUnlock, "Unlock again")
        XCTAssertTrue(closes.isEmpty)

        // Fixed and tried again: the line goes while it runs.
        cli.unlockAnswers = [.success(RecoveryUnlockAnswer(ok: true, alreadyUnlocked: false))]
        await model.unlock()
        XCTAssertNil(model.errorLine)
        XCTAssertEqual(model.phase, .done)
    }

    func testRereadCodesCloseTheSheet() async {
        let verdicts: [(RecoveryErrorCode, RecoveryFileState)] = [
            (.otherKey, .otherKey), (.recoveryCorrupt, .corrupt), (.recoveryMissing, .absent)
        ]
        for (code, verdict) in verdicts {
            cli = FakeCLI()
            closes = []
            cli.unlockAnswers = [.failure(Self.refusal(code))]
            let model = makeModel()
            model.edit(Self.phrase)
            await model.unlock()
            XCTAssertEqual(closes, [.reread(verdict)], "\(code)")
            XCTAssertEqual(model.text, "", "\(code): the phrase is cleared")
        }
    }

    /// `wrong_key`: no phrase helps, so the sheet closes for the wrong-key
    /// variant and the phrase goes.
    func testWrongKeyClosesTheSheet() async {
        cli.unlockAnswers = [.failure(Self.refusal(.wrongKey))]
        let model = makeModel()
        model.edit(Self.phrase)
        await model.unlock()
        XCTAssertEqual(closes, [.wrongKey])
        XCTAssertEqual(model.text, "", "the phrase is cleared")
        XCTAssertEqual(model.phase, .entry)
    }

    /// Every other code, and a launch failure, stays in the sheet with its
    /// sentence and the text.
    func testEveryOtherCodeStaysInTheSheet() async {
        var failures = RecoveryErrorCode.allCases
            .filter { !RecoveryUnlockModel.rereadCodes.contains($0) && $0 != .wrongKey }
            .map(Self.refusal)
        failures.append(.launch("Watchtower couldn't finish (exit code 2)."))
        XCTAssertTrue(failures.contains(Self.refusal(.unknown)))
        XCTAssertTrue(failures.contains(Self.refusal(.notAPhrase)))
        for failure in failures {
            closes = []
            cli.unlockAnswers = [.failure(failure)]
            let model = makeModel()
            model.edit(Self.phrase)
            await model.unlock()
            XCTAssertEqual(model.phase, .entry, "\(failure)")
            XCTAssertEqual(model.errorLine, failure.message, "\(failure)")
            XCTAssertEqual(model.text, Self.phrase, "\(failure)")
            XCTAssertTrue(closes.isEmpty, "\(failure)")
        }
    }

    func testSuccessAndAlreadyUnlockedReachDone() async {
        for already in [false, true] {
            closes = []
            cli.unlockAnswers = [.success(RecoveryUnlockAnswer(ok: true, alreadyUnlocked: already))]
            let model = makeModel()
            model.edit(Self.phrase)
            await model.unlock()
            XCTAssertEqual(model.phase, .done)
            XCTAssertEqual(model.text, "", "Done clears the phrase")
            XCTAssertTrue(closes.isEmpty, "Done waits for Continue")

            model.continueAfterUnlock()
            XCTAssertEqual(closes, [.reopen])
        }
    }

    func testContinueOnlyOnDone() {
        let model = makeModel()
        model.edit(Self.phrase)
        model.continueAfterUnlock()
        XCTAssertTrue(closes.isEmpty)
    }

    /// While the CLI runs the field takes no edit and Cancel does nothing.
    func testWorkingLocksTheSheet() async throws {
        let gate = Gate()
        let slow = SlowCLI(gate: gate)
        let model = RecoveryUnlockModel(cli: slow) { [weak self] in self?.closes.append($0) }
        model.edit(Self.phrase)
        let run = Task { await model.unlock() }
        await slow.started.wait()
        XCTAssertEqual(model.phase, .working)
        XCTAssertFalse(model.canUnlock)
        model.edit("x")
        model.cancel()
        XCTAssertEqual(model.text, Self.phrase)
        XCTAssertTrue(closes.isEmpty)
        await gate.open()
        await run.value
        XCTAssertEqual(model.phase, .done)
    }

    func testCancelAndDismissalClearThePhrase() async {
        let model = makeModel()
        model.edit(Self.phrase)
        model.cancel()
        XCTAssertEqual(model.text, "")
        XCTAssertEqual(closes, [.cancelled])

        cli.unlockAnswers = [.failure(Self.refusal(.wrongPhrase))]
        let other = makeModel()
        other.edit(Self.phrase)
        await other.unlock()
        other.dismissed()
        XCTAssertEqual(other.text, "")
        XCTAssertNil(other.errorLine)
    }
}

/// A one-shot latch for the working-state test.
private actor Gate {
    private var isOpen = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func open() {
        isOpen = true
        waiters.forEach { $0.resume() }
        waiters = []
    }

    func wait() async {
        if isOpen { return }
        await withCheckedContinuation { waiters.append($0) }
    }
}

/// An unlock that waits for its gate; `started` opens when it is called.
private final class SlowCLI: RecoveryCLI, @unchecked Sendable {
    let gate: Gate
    let started = Gate()

    init(gate: Gate) { self.gate = gate }

    func create() async throws -> RecoveryCreateAnswer { throw RecoveryCLIError.launch("unused") }
    func forget() async throws -> RecoveryForgetAnswer { throw RecoveryCLIError.launch("unused") }
    func unlock(phrase: String) async throws -> RecoveryUnlockAnswer {
        await started.open()
        await gate.wait()
        return RecoveryUnlockAnswer(ok: true, alreadyUnlocked: false)
    }
}
