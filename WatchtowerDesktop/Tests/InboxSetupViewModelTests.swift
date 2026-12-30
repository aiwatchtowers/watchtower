import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The logic of the Inbox setup (spec 2026-12-30-inbox-setup-mac) over fakes
/// of its three services and a hand-moved clock.
@MainActor
final class InboxSetupViewModelTests: XCTestCase {
    private typealias Rig = InboxSetupRig
    private static let changed = "The rules changed meanwhile. Look again."
    private static let tooLong = "Your words are too long: 4,000 characters at most"
    private static let down = "Watchtower's background service isn't running"

    // MARK: - Opening

    func testNoDataShowsOnlyTheField() async {
        let rig = Rig()
        XCTAssertEqual(rig.model.screen, .loading)
        XCTAssertEqual(rig.model.state, "")
        rig.tower.setup.hasData = false
        rig.tower.setup.waiting = 0
        await rig.model.load()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.model.state, "new")
        XCTAssertEqual(rig.model.guesses, [])
        XCTAssertEqual(rig.model.words, "")
        XCTAssertFalse(rig.model.canSetUp)
        XCTAssertEqual(rig.model.skipTitle, "Just show what waits for me")
    }

    func testSkipTitleCountsWhatWaits() async {
        let rig = Rig()
        rig.tower.setup.waiting = 12
        await rig.model.load()
        XCTAssertEqual(rig.model.skipTitle, "Just show what waits for me · 12")
    }

    func testUnreadableSetupOffersTryAgain() async {
        let rig = Rig()
        rig.tower.getError = TowerWriteError(Self.down)
        await rig.model.load()
        XCTAssertEqual(rig.model.screen, .unreadable(Self.down))
        XCTAssertEqual(rig.model.state, "", "not known")

        rig.tower.getError = nil
        await rig.model.load()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.model.guesses.count, 2)
    }

    func testAReloadThatFailsKeepsTheScreen() async {
        let rig = Rig()
        await rig.model.load()
        rig.model.words = "less of #release"
        rig.tower.getError = TowerWriteError(Self.down)
        await rig.model.load()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.model.words, "less of #release")
    }

    func testAnOlderReadDoesNotReplaceANewerOne() async {
        let rig = Rig()
        let gate = HeldGate()
        rig.tower.getGate = gate
        let old = Task { await rig.model.load() }
        await eventually { gate.isHolding }
        rig.tower.setup.waiting = 7
        await rig.model.load()
        gate.release()
        await old.value
        XCTAssertEqual(rig.model.waiting, 7)
        XCTAssertEqual(rig.model.screen, .words)
    }

    /// A view's `.task` ends with the view; the read does not become an error.
    func testAReadOutlivesTheViewThatAskedForIt() async {
        let rig = Rig()
        let gate = HeldGate()
        rig.tower.getGate = gate
        let view = Task { await rig.model.load() }
        await eventually { gate.isHolding }
        view.cancel()
        gate.release()
        await view.value
        XCTAssertEqual(rig.model.screen, .words)
    }

    func testUnreadableKeptWordsAreNotOverwritten() async {
        let rig = Rig()
        rig.store.row = .kept(kept("less of #release"))
        rig.store.readError = TowerWriteError("The database is locked.")
        await rig.model.load()
        XCTAssertEqual(rig.model.screen, .unreadable("The database is locked."))

        rig.model.receive(words: "and DEMO-12")
        await turns() // a timer, if there were one, is on the clock
        rig.clock.advance(by: .seconds(10))
        await turns()
        XCTAssertEqual(rig.store.writes, [], "what was not read is not written over")

        rig.store.readError = nil
        await rig.model.load()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.model.words, "less of #release\nand DEMO-12", "nothing is lost")
    }

    func testDamagedKeptWordsOfferStartOver() async {
        let rig = Rig(state: "skipped", words: "saved words")
        rig.store.row = .damaged
        await rig.model.load()
        XCTAssertEqual(rig.model.screen, .damaged)
        await rig.model.load()
        XCTAssertEqual(rig.model.screen, .damaged)
        XCTAssertEqual(rig.store.writes, [], "nothing is removed without the press")

        await rig.model.startOver()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.model.words, "saved words")
        XCTAssertEqual(rig.store.writes, [nil])
        XCTAssertEqual(rig.tower.saves, [])
    }

    func testStartOverWithSavedRulesOpensTheFieldAndKeepsThem() async {
        let rig = Rig(state: "rules", words: "saved words", rules: [Self.savedWords])
        rig.store.row = .damaged
        await rig.model.load()
        XCTAssertEqual(rig.model.savedRules, [Self.savedWords])
        await rig.model.startOver()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertTrue(rig.model.backFromWords())
        XCTAssertEqual(rig.model.rules, [Self.savedWords])
    }

    func testAFailedStartOverIsTriedAgain() async {
        let rig = Rig(state: "skipped", words: "saved words")
        rig.store.row = .damaged
        await rig.model.load()
        rig.store.writeError = TowerWriteError(Self.down)
        await rig.model.startOver()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.model.words, "saved words")
        XCTAssertEqual(rig.store.row, .damaged)
        await sleeper(rig, at: .seconds(5))
        rig.store.writeError = nil
        rig.clock.advance(by: .seconds(5))
        await eventually { rig.store.row == .none }
        XCTAssertEqual(rig.store.writes, [nil])
    }

    // MARK: - The field

    func testSetUpNeedsWordsOrAGuess() async throws {
        let rig = Rig()
        await rig.model.load()
        XCTAssertFalse(rig.model.canSetUp)
        rig.model.words = " \n"
        XCTAssertFalse(rig.model.canSetUp)
        rig.model.words = "less of #release"
        XCTAssertTrue(rig.model.canSetUp)
        rig.model.words = ""
        let guess = try XCTUnwrap(rig.model.guesses.first)
        rig.model.setMark(false, for: guess)
        XCTAssertEqual(rig.model.mark(of: guess), false)
        XCTAssertFalse(rig.model.canSetUp)
        rig.model.setMark(true, for: guess)
        XCTAssertEqual(rig.model.mark(of: guess), true)
        XCTAssertTrue(rig.model.canSetUp)
        rig.model.setMark(nil, for: guess)
        XCTAssertNil(rig.model.mark(of: guess))
        XCTAssertFalse(rig.model.canSetUp)
        rig.model.setUp()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.draft.calls, [])
    }

    func testWordsTooLong() async {
        let rig = Rig()
        await rig.model.load()
        rig.model.words = String(repeating: "a", count: 4_000)
        XCTAssertTrue(rig.model.canSetUp)
        XCTAssertNil(rig.model.tooLongLine)
        rig.model.words += "b"
        XCTAssertFalse(rig.model.canSetUp)
        XCTAssertEqual(rig.model.tooLongLine, Self.tooLong)
        // Go counts code points: this is 4,002 of them in 2,001 letters.
        rig.model.words = String(repeating: "e\u{301}", count: 2_001)
        XCTAssertEqual(rig.model.tooLongLine, Self.tooLong)
    }

    /// Go offers one guess of a kind, so a sync can put another in its place.
    func testMarkOnAGoneGuessIsSentWithTheDraft() async {
        let marked = InboxSetupKept(words: "", important: [Self.mark(Self.personGuess)], notReally: [])
        let rig = Rig()
        rig.store.row = .kept(marked)
        await rig.model.load()
        XCTAssertTrue(rig.model.canSetUp)

        rig.tower.setup.guesses = [Self.channelGuess]
        await rig.model.load()
        await turns()
        XCTAssertEqual(rig.store.row, .kept(marked), "a read takes nothing out of the row")
        XCTAssertFalse(rig.model.canSetUp, "what is not shown enables nothing")

        rig.model.words = "less"
        await passHalfASecond(rig)
        await eventually { rig.store.writes.count == 1 }
        XCTAssertEqual(rig.store.writes, [
            InboxSetupKept(words: "less", important: [Self.mark(Self.personGuess)], notReally: [])
        ])
        rig.draft.answer = .failure(InboxSetupDraftError.noAnswer)
        await setUp(rig)
        XCTAssertEqual(rig.draft.calls, [.init(words: "less", important: [Self.mark(Self.personGuess)])])
        XCTAssertFalse(rig.model.canSaveGuesses)

        rig.tower.setup.guesses = [Self.personGuess]
        await rig.model.load()
        XCTAssertEqual(rig.model.mark(of: Self.personGuess), true, "offered again, with its mark")
        XCTAssertTrue(rig.model.canSaveGuesses)
    }

    func testEmptyingTheWordsRemovesHiddenMarksToo() async {
        let rig = Rig()
        rig.store.row = .kept(InboxSetupKept(
            words: "less", important: [Self.mark(Self.personGuess)], notReally: [Self.mark(Self.channelGuess)]))
        rig.tower.setup.guesses = [Self.channelGuess]
        await rig.model.load()
        rig.model.words = ""
        await passHalfASecond(rig)
        await eventually { rig.store.writes.count == 1 }
        XCTAssertNotEqual(rig.store.row, .none, "a mark on the screen is left")

        rig.model.setMark(nil, for: Self.channelGuess)
        await passHalfASecond(rig)
        await eventually { rig.store.row == .none }
        rig.model.words = "less"
        await setUp(rig)
        XCTAssertEqual(rig.draft.calls, [.init(words: "less", important: [])])
    }

    /// Only the owner empties the row: a retry after the guess went does not.
    func testARetryKeepsAMarkThatIsNoLongerShown() async {
        let rig = Rig()
        await rig.model.load()
        rig.store.writeError = TowerWriteError(Self.down)
        rig.model.setMark(true, for: Self.personGuess)
        await passHalfASecond(rig)
        await sleeper(rig, at: .milliseconds(5_500))
        rig.tower.setup.guesses = []
        await rig.model.load()
        rig.store.writeError = nil
        rig.clock.advance(by: .seconds(5))
        await eventually { rig.store.writes.count == 1 }
        XCTAssertEqual(rig.store.row, .kept(InboxSetupKept(
            words: "", important: [Self.mark(Self.personGuess)], notReally: [])))
    }

    func testReceiveAddsANewLineAndCallsNothing() async {
        let rig = Rig()
        await rig.model.load()
        rig.model.receive(words: "a")
        XCTAssertEqual(rig.model.words, "a")
        rig.model.receive(words: "b")
        XCTAssertEqual(rig.model.words, "a\nb")
        rig.model.receive(words: "b\n")
        XCTAssertEqual(rig.model.words, "a\nb", "the same press twice")
        rig.model.receive(words: "a\nb")
        rig.model.receive(words: "  ")
        XCTAssertEqual(rig.model.words, "a\nb")
        rig.model.words = "tab"
        rig.model.receive(words: "b")
        XCTAssertEqual(rig.model.words, "tab\nb", "the end of a word is not the line")
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.draft.calls, [])
        XCTAssertEqual(rig.tower.saves, [])
    }

    // MARK: - The kept words

    func testWordsAreKeptHalfASecondAfterTheLastChange() async {
        let rig = Rig()
        await rig.model.load()
        rig.model.words = "less"
        await sleeper(rig, at: .milliseconds(500))
        rig.clock.advance(by: .milliseconds(400))
        rig.model.words = "less of #release"
        await sleeper(rig, at: .milliseconds(900))
        rig.clock.advance(by: .milliseconds(499))
        await turns()
        XCTAssertEqual(rig.store.writes, [])
        rig.clock.advance(by: .milliseconds(1))
        await eventually { rig.store.writes.count == 1 }
        XCTAssertEqual(rig.store.writes, [kept("less of #release")])
    }

    func testKeptWordsGoOnlyAfterASave() async {
        // Cancel, a failure, ‹ and stop: the row stays.
        let rig = await typed("less of #release")
        let gate = HeldGate()
        rig.draft.gate = gate
        rig.model.setUp()
        await eventually { gate.isHolding }
        rig.model.cancelDraft()
        gate.release()
        rig.draft.answer = .failure(InboxSetupDraftError("no provider"))
        await setUp(rig)
        XCTAssertEqual(rig.model.screen, .words)
        rig.draft.answer = .success(InboxSetupDraft(rules: [Self.drafted], wishes: []))
        await setUp(rig)
        rig.model.leaveCheck()
        XCTAssertFalse(rig.model.backFromWords())
        rig.model.stop()
        await turns()
        XCTAssertEqual(rig.store.row, .kept(kept("less of #release")))
        XCTAssertFalse(rig.store.writes.contains(nil))

        // Looks Right, Just show what waits for me, and all emptied: gone.
        let right = await typed("less of #release")
        await setUp(right)
        let saved = await right.model.looksRight(in: .first)
        XCTAssertTrue(saved)
        await eventually { right.store.row == .none }

        let skipped = await typed("less of #release")
        let done = await skipped.model.skip()
        XCTAssertTrue(done)
        await eventually { skipped.store.row == .none }

        let emptied = await typed("less of #release")
        emptied.model.words = ""
        await passHalfASecond(emptied)
        await eventually { emptied.store.row == .none }
    }

    func testAFailedRemovalIsTriedAgain() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        rig.store.writeError = TowerWriteError(Self.down)
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertTrue(saved)
        let retry = rig.clock.now.offset + .seconds(5)
        await sleeper(rig, at: retry)
        XCTAssertNil(rig.model.unsavedLine, "the words were saved")
        rig.store.writeError = nil
        rig.clock.advance(by: .seconds(5))
        await eventually { rig.store.row == .none }
    }

    func testDraftWriteFailureIsShownAndRetried() async {
        let rig = Rig()
        await rig.model.load()
        rig.store.writeError = TowerWriteError(Self.down)
        rig.model.words = "less"
        await passHalfASecond(rig)
        await eventually { rig.model.unsavedLine != nil }
        XCTAssertEqual(rig.model.unsavedLine, "Not saved yet: \(Self.down)")
        XCTAssertEqual(rig.model.words, "less")

        // Every 5 seconds.
        await sleeper(rig, at: .milliseconds(5_500))
        rig.clock.advance(by: .seconds(5))
        await eventually { rig.store.attempts == 2 }
        await sleeper(rig, at: .milliseconds(10_500))
        XCTAssertNotNil(rig.model.unsavedLine)

        // And at the next change, with the newest text.
        rig.store.writeError = nil
        rig.model.words = "less of #release"
        await passHalfASecond(rig)
        await eventually { rig.model.unsavedLine == nil }
        XCTAssertEqual(rig.store.writes, [kept("less of #release")])
        XCTAssertEqual(rig.clock.sleeperCount, 0, "nothing left to try again")
    }

    /// The words are empty and saved, so nothing but the mark tells that the
    /// owner changed something.
    func testAMarkTakenOffThatCannotBeWrittenIsTold() async {
        let rig = Rig()
        await rig.model.load()
        rig.model.setMark(true, for: Self.personGuess)
        await passHalfASecond(rig)
        await eventually { rig.store.writes.count == 1 }

        rig.store.writeError = TowerWriteError(Self.down)
        rig.model.setMark(nil, for: Self.personGuess)
        await passHalfASecond(rig)
        await sleeper(rig, at: rig.clock.now.offset + .seconds(5)) // the write failed
        XCTAssertEqual(rig.model.unsavedLine, "Not saved yet: \(Self.down)")

        // A line already shown stays while the write still fails.
        rig.model.setMark(false, for: Self.personGuess)
        await passHalfASecond(rig)
        await sleeper(rig, at: rig.clock.now.offset + .seconds(5))
        rig.model.setMark(nil, for: Self.personGuess)
        await passHalfASecond(rig)
        await sleeper(rig, at: rig.clock.now.offset + .seconds(5))
        XCTAssertEqual(rig.model.unsavedLine, "Not saved yet: \(Self.down)")

        rig.store.writeError = nil
        rig.clock.advance(by: .seconds(5))
        await eventually { rig.store.row == .none }
        XCTAssertNil(rig.model.unsavedLine)
    }

    func testTypingDuringAWriteKeepsTheLastText() async {
        let rig = Rig()
        await rig.model.load()
        let gate = HeldGate()
        rig.store.writeGate = gate
        rig.model.words = "a"
        await passHalfASecond(rig)
        await eventually { gate.isHolding }
        rig.model.words = "ab"
        await passHalfASecond(rig)
        await turns()
        XCTAssertEqual(rig.store.attempts, 1, "one write at a time, so an old text never lands last")
        gate.release()
        await eventually { rig.store.writes.count == 2 }
        XCTAssertEqual(rig.store.writes, [kept("a"), kept("ab")])
        XCTAssertEqual(rig.store.row, .kept(kept("ab")))
    }

    // MARK: - The draft

    func testSetUpSendsTheWordsAndTheImportantOnes() async {
        let rig = Rig()
        await rig.model.load()
        rig.model.words = "less of #release"
        rig.model.setMark(true, for: Self.personGuess)
        rig.model.setMark(false, for: Self.channelGuess)
        rig.draft.answer = .success(InboxSetupDraft(rules: [Self.drafted], wishes: ["A line"]))
        await setUp(rig)
        XCTAssertEqual(rig.draft.calls, [.init(words: "less of #release", important: [Self.mark(Self.personGuess)])])
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertEqual(rig.model.rules, [Self.drafted])
        XCTAssertEqual(rig.model.wishes, ["A line"])
        await eventually { rig.store.writes.count == 1 }
        XCTAssertEqual(rig.clock.now.offset, .zero, "kept at once before the call")
    }

    func testDraftFailureKeepsWordsAndOffersGuesses() async {
        let rig = await typed("less of #release")
        rig.model.setMark(true, for: Self.personGuess)
        XCTAssertFalse(rig.model.canSaveGuesses, "not before a failure")
        rig.draft.answer = .failure(InboxSetupDraftError.noAnswer)
        await setUp(rig)
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.model.draftError, "No answer from the AI in 90 seconds")
        XCTAssertEqual(rig.model.words, "less of #release")
        XCTAssertEqual(rig.model.mark(of: Self.personGuess), true)
        XCTAssertTrue(rig.model.canSaveGuesses)
        XCTAssertTrue(rig.model.canSetUp, "Try Again")

        rig.draft.answer = .success(InboxSetupDraft(rules: [Self.drafted], wishes: []))
        await setUp(rig)
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertNil(rig.model.draftError)
    }

    func testSaveMyGuessesOnlyWithAnImportantOne() async {
        let rig = await typed("less of #release")
        rig.draft.answer = .failure(InboxSetupDraftError.noAnswer)
        await setUp(rig)
        rig.model.setMark(false, for: Self.channelGuess)
        XCTAssertFalse(rig.model.canSaveGuesses)
        rig.model.saveGuesses()
        XCTAssertEqual(rig.model.screen, .words)

        rig.model.setMark(true, for: Self.personGuess)
        XCTAssertTrue(rig.model.canSaveGuesses, "marked after the failure")
        rig.model.saveGuesses()
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertEqual(rig.model.rules, [Self.personGuess.rule])
        XCTAssertEqual(rig.draft.calls.count, 1, "without AI")
        XCTAssertNil(rig.model.draftError)
    }

    func testLateAnswerAfterCancelIsDropped() async {
        let rig = await typed("less of #release")
        let gate = HeldGate()
        rig.draft.gate = gate
        rig.model.setUp()
        await eventually { gate.isHolding }
        rig.model.cancelDraft()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertNil(rig.model.draftError)
        XCTAssertEqual(rig.model.words, "less of #release")

        // The first answer comes while a second call runs.
        let second = HeldGate()
        rig.draft.gate = second
        rig.model.setUp()
        await eventually { second.isHolding }
        gate.release()
        await eventually { rig.draft.answered == 1 }
        await turns()
        XCTAssertEqual(rig.draft.cancelled, 1, "the call was told to end")
        XCTAssertEqual(rig.model.screen, .drafting)
        second.release()
        await eventually { rig.model.screen == .check }
    }

    func testLeavingTheTabKeepsTheCall() async {
        let rig = await typed("less of #release")
        let gate = HeldGate()
        rig.draft.gate = gate
        rig.model.setUp()
        await eventually { gate.isHolding }
        XCTAssertFalse(rig.model.backFromWords(), "‹ only leaves")
        await rig.model.load()
        await rig.model.openEdit()
        rig.model.setUp()
        XCTAssertEqual(rig.model.screen, .drafting)
        gate.release()
        await eventually { rig.model.screen == .check }
        XCTAssertEqual(rig.draft.calls.count, 1)
        await rig.model.load()
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertEqual(rig.model.rules, [Self.drafted], "the list waits, unsaved")
    }

    func testStopEndsTheCallAndKeepsTheWords() async {
        let rig = await typed("less of #release")
        let gate = HeldGate()
        rig.draft.gate = gate
        rig.model.setUp()
        await eventually { gate.isHolding }
        let writes = rig.store.attempts
        rig.model.stop()
        gate.release()
        await eventually { rig.draft.answered == 1 }
        await turns()
        XCTAssertEqual(rig.draft.cancelled, 1)
        XCTAssertNotEqual(rig.model.screen, .check, "the answer goes nowhere")
        XCTAssertEqual(rig.model.words, "less of #release")
        rig.model.words = "typed after"
        rig.model.setUp()
        await turns() // a timer, if there were one, is on the clock
        rig.clock.advance(by: .seconds(10))
        await turns()
        XCTAssertEqual(rig.store.attempts, writes, "nothing is written after it")
        XCTAssertEqual(rig.store.row, .kept(kept("less of #release")))
        XCTAssertEqual(rig.draft.calls.count, 1)
    }

    func testKeptRulesCountTowardsTheLimit() async {
        let saved = (0..<3).map { Self.rule("g\($0)", origin: "guess", senders: ["1:S\($0)"]) }
        let rig = Rig(state: "rules", words: "old", rules: saved)
        await rig.model.load()
        await rig.model.openEdit()
        rig.model.editWords()
        rig.draft.answer = .success(InboxSetupDraft(
            rules: (0..<19).map { Self.rule("", senders: ["1:D\($0)"]) }, wishes: []))
        await setUp(rig)
        XCTAssertEqual(rig.model.rules.count, 22)
        XCTAssertEqual(rig.model.tooManyLine, "Up to 20 rules. Remove 2 to go on")
        XCTAssertFalse(rig.model.canLookRight)
        let refused = await rig.model.looksRight(in: .first)
        XCTAssertFalse(refused)
        XCTAssertEqual(rig.tower.saves, [])

        rig.model.remove(rig.model.rules[0])
        XCTAssertEqual(rig.model.tooManyLine, "Up to 20 rules. Remove 1 to go on")
        rig.model.remove(saved[2])
        XCTAssertNil(rig.model.tooManyLine)
        XCTAssertTrue(rig.model.canLookRight)
        XCTAssertFalse(rig.model.rules.contains(saved[2]))
    }

    // MARK: - The check screen

    func testNothingIsSavedBeforeLooksRight() async {
        let rig = await typed("less of #release")
        rig.model.setMark(true, for: Self.personGuess)
        let gate = HeldGate()
        rig.draft.gate = gate
        rig.model.setUp()
        await eventually { gate.isHolding }
        rig.model.cancelDraft()
        gate.release()
        rig.draft.answer = .failure(InboxSetupDraftError.noAnswer)
        await setUp(rig)
        rig.model.saveGuesses()
        rig.model.remove(Self.personGuess.rule)
        rig.model.editWords()
        XCTAssertTrue(rig.model.backFromWords())
        rig.model.leaveCheck()
        rig.model.receive(words: "and DEMO-12")
        await rig.model.openEdit()
        await rig.model.load()
        await rig.model.finishForQuit()
        XCTAssertEqual(rig.tower.saves, [])
        XCTAssertEqual(rig.tower.setup.state, "new")
    }

    func testWordsChangedLine() async {
        let line = "Your words changed after this list was made. Edit My Words and Set Up Inbox to use them."
        let rig = await typed("less of #release")
        let gate = HeldGate()
        rig.draft.gate = gate
        rig.model.setUp()
        await eventually { gate.isHolding }
        rig.model.receive(words: "and DEMO-12")
        XCTAssertNil(rig.model.wordsChangedLine)
        gate.release()
        await eventually { rig.model.screen == .check }
        XCTAssertEqual(rig.model.wordsChangedLine, line)
        XCTAssertTrue(rig.model.canLookRight)

        rig.model.editWords()
        rig.model.words = " less of #release\n"
        XCTAssertTrue(rig.model.backFromWords())
        XCTAssertNil(rig.model.wordsChangedLine, "trimmed, they are the same")

        rig.model.receive(words: "and DEMO-12")
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertTrue(saved)
        XCTAssertEqual(rig.tower.saves.map(\.words), [rig.model.words], "saves both")
        XCTAssertNil(rig.model.wordsChangedLine)
    }

    func testBackFromWordsKeepsTheList() async {
        let rig = await typed("less of #release")
        XCTAssertFalse(rig.model.backFromWords(), "no list yet")
        await setUp(rig)
        rig.model.editWords()
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertTrue(rig.model.backFromWords())
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertEqual(rig.model.rules, [Self.drafted])
        XCTAssertEqual(rig.draft.calls.count, 1)

        rig.model.leaveCheck()
        XCTAssertEqual(rig.model.rules, [], "an unsaved list is dropped")
        XCTAssertEqual(rig.model.words, "less of #release")
        XCTAssertFalse(rig.model.backFromWords())
    }

    func testANewDraftInTuneKeepsTheImportantRuleAndTheSavedList() async {
        let saved = [Self.savedWords, Self.savedGuess]
        let rig = Rig(state: "rules", words: "old", rules: saved)
        await rig.model.load()
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertEqual(rig.model.rules, saved)
        rig.model.editWords()
        rig.model.words = "less of #release"
        await setUp(rig)
        XCTAssertEqual(rig.model.rules, [Self.drafted, Self.savedGuess])
        XCTAssertEqual(rig.model.savedRules, saved, "until Looks Right")

        rig.model.remove(Self.savedGuess)
        rig.model.editWords()
        await setUp(rig)
        XCTAssertEqual(rig.model.rules, [Self.drafted], "a removed rule does not come back")

        rig.model.leaveCheck()
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.rules, saved)
        XCTAssertEqual(rig.model.words, "less of #release")
    }

    func testOpenEditReadsAgain() async {
        let rig = Rig(state: "rules", words: "old", rules: [Self.savedWords])
        await rig.model.load()
        rig.tower.changeElsewhere(rules: [Self.savedGuess], words: "newer")
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.rules, [Self.savedGuess])
        XCTAssertEqual(rig.model.words, "newer", "a field nobody typed into follows the saved words")
        XCTAssertNil(rig.model.wordsChangedLine)

        rig.tower.getError = TowerWriteError(Self.down)
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.screen, .unreadable(Self.down))
        rig.tower.getError = nil
        await rig.model.load()
        XCTAssertEqual(rig.model.screen, .check, "Try Again goes on to the rules")
    }

    func testReloadUnderAShownListKeepsItsRevision() async {
        let rig = Rig(state: "rules", words: "old", rules: [Self.savedWords])
        await rig.model.load()
        await rig.model.openEdit()
        rig.model.editWords()
        await setUp(rig)
        rig.tower.changeElsewhere(rules: [Self.savedGuess], words: "old")
        await rig.model.load()
        XCTAssertEqual(rig.model.savedRules, [Self.savedGuess], "Tune's row is right")
        XCTAssertEqual(rig.model.rules, [Self.drafted], "the list under the owner's eyes is not")

        let saved = await rig.model.looksRight(in: .first)
        XCTAssertFalse(saved)
        XCTAssertEqual(rig.tower.saves.map(\.revision), [1])
        XCTAssertEqual(rig.tower.setup.rules, [Self.savedGuess], "not written over")
        XCTAssertEqual(rig.model.changedLine, Self.changed)
        XCTAssertEqual(rig.model.rules, [Self.savedGuess])
    }

    func testAReloadUnderAnUntouchedListSaysNothingOfTheWords() async {
        let rig = Rig(state: "rules", words: "old", rules: [Self.savedWords])
        await rig.model.load()
        await rig.model.openEdit()
        rig.tower.changeElsewhere(rules: [Self.savedGuess], words: "newer")
        await rig.model.load()
        XCTAssertEqual(rig.model.rules, [Self.savedWords])
        XCTAssertNil(rig.model.wordsChangedLine, "the owner changed nothing")
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.words, "newer")
        XCTAssertNil(rig.model.wordsChangedLine)
    }

    /// The first draft failed, and the setup was finished elsewhere meanwhile.
    func testRulesSavedElsewhereAreNotReplacedUnseen() async {
        for goesThroughEdit in [true, false] {
            let rig = await typed("less of #release")
            rig.draft.answer = .failure(InboxSetupDraftError.noAnswer)
            await setUp(rig)
            rig.tower.changeElsewhere(rules: [Self.savedWords], words: "elsewhere")
            await rig.model.load()
            XCTAssertEqual(rig.model.screen, .words)
            rig.draft.answer = .success(InboxSetupDraft(rules: [Self.drafted], wishes: []))
            if goesThroughEdit {
                await rig.model.openEdit()
                XCTAssertEqual(rig.model.screen, .check)
                XCTAssertEqual(rig.model.rules, [Self.savedWords], "shown first")
                XCTAssertEqual(rig.model.words, "less of #release")
                XCTAssertNil(rig.model.draftError)
            } else {
                await setUp(rig)
                XCTAssertEqual(rig.model.rules, [Self.drafted, Self.savedWords], "beside the draft, to be removed or not")
            }
        }
    }

    /// A rule was removed in Learned Rules since the draft failed. A list made
    /// before that could not be saved, so Edit shows the rules as they are now.
    func testEditAfterAFailureShowsTheCurrentRules() async {
        for (isUnsaved, left) in [(false, [Self.savedWords]), (true, [Self.savedWords]), (false, [])] {
            let rig = Rig(state: "rules", words: "old", rules: [Self.savedWords, Self.savedGuess])
            await rig.model.load()
            await rig.model.openEdit()
            if isUnsaved { rig.model.remove(Self.savedWords) }
            rig.model.editWords()
            rig.model.words = "less of #release"
            rig.draft.answer = .failure(InboxSetupDraftError.noAnswer)
            await setUp(rig)
            await rig.model.openEdit()
            XCTAssertNotNil(rig.model.draftError, "nothing has changed: the failure stays")

            rig.tower.changeElsewhere(rules: left, words: "old")
            await rig.model.load()
            await rig.model.openEdit()
            XCTAssertEqual(rig.model.rules, left)
            XCTAssertEqual(rig.model.screen, left.isEmpty ? .words : .check)
            XCTAssertNil(rig.model.draftError)
            XCTAssertEqual(rig.model.words, "less of #release")
        }
    }

    func testStartOverDoesNotReplaceTheSavedRulesUnseen() async {
        let rig = Rig(state: "rules", words: "saved words", rules: [Self.savedWords])
        rig.store.row = .damaged
        await rig.model.load()
        await rig.model.startOver()
        await setUp(rig)
        XCTAssertEqual(rig.model.rules, [Self.drafted, Self.savedWords])
        rig.model.editWords()
        await setUp(rig)
        XCTAssertEqual(rig.model.rules, [Self.drafted], "seen now, so a new draft replaces it")
    }

    /// The change comes while the AI works: the list was still made on the
    /// rules the owner saw.
    func testReloadDuringTheCallKeepsTheRevision() async {
        let rig = Rig(state: "rules", words: "old", rules: [Self.savedWords])
        await rig.model.load()
        await rig.model.openEdit()
        rig.model.editWords()
        let gate = HeldGate()
        rig.draft.gate = gate
        rig.model.setUp()
        await eventually { gate.isHolding }
        rig.tower.changeElsewhere(rules: [Self.savedGuess], words: "old")
        await rig.model.load()
        gate.release()
        await eventually { rig.model.screen == .check }
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertFalse(saved)
        XCTAssertEqual(rig.tower.setup.rules, [Self.savedGuess])
    }

    // MARK: - Looks Right

    func testLooksRightSavesTheListAndReadsAgain() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertTrue(saved)
        XCTAssertEqual(rig.tower.saves, [.init(state: "rules", words: "less of #release", revision: 1, rules: [Self.drafted])])
        XCTAssertEqual(rig.model.state, "rules")
        XCTAssertEqual(rig.model.savedRules.map(\.key), ["k0"], "as saved, with its key")
        XCTAssertEqual(rig.model.rules, rig.model.savedRules)
        XCTAssertFalse(rig.model.isSaving)
    }

    /// The save landed and only the read after it failed.
    func testASaveIsDoneWhenTheReadAfterItFails() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        rig.tower.failsReadsAfterASave = true
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertTrue(saved)
        XCTAssertEqual(rig.model.state, "rules")
        XCTAssertEqual(rig.model.savedRules, [Self.drafted])
        XCTAssertNil(rig.model.saveError)
    }

    func testNoRulesLeftStillSaves() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        rig.model.remove(Self.drafted)
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertTrue(rig.model.canLookRight)
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertTrue(saved)
        XCTAssertEqual(rig.tower.saves.map(\.state), ["rules"])
        XCTAssertEqual(rig.tower.saves.map(\.rules), [[]])
        XCTAssertEqual(rig.model.state, "rules")
    }

    func testDoubleLooksRightSavesOnce() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        let gate = HeldGate()
        rig.tower.saveGate = gate
        let first = Task { await rig.model.looksRight(in: .first) }
        await eventually { gate.isHolding }
        XCTAssertTrue(rig.model.isSaving)
        XCTAssertFalse(rig.model.canLookRight)
        let second = await rig.model.looksRight(in: .first)
        XCTAssertFalse(second)
        rig.model.remove(Self.drafted)
        rig.model.editWords()
        rig.model.leaveCheck()
        XCTAssertEqual(rig.model.rules, [Self.drafted], "the list being saved does not change")
        gate.release()
        let saved = await first.value
        XCTAssertTrue(saved)
        XCTAssertEqual(rig.tower.saves.count, 1)
    }

    func testWordsAddedDuringASaveAreKept() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        let gate = HeldGate()
        rig.tower.saveGate = gate
        let press = Task { await rig.model.looksRight(in: .first) }
        await eventually { gate.isHolding }
        rig.model.receive(words: "and DEMO-12")
        gate.release()
        let saved = await press.value
        XCTAssertTrue(saved)
        await passHalfASecond(rig)
        await eventually { rig.store.row == .kept(self.kept("less of #release\nand DEMO-12")) }
        XCTAssertEqual(rig.model.words, "less of #release\nand DEMO-12")
        XCTAssertFalse(rig.store.writes.contains(nil))
    }

    /// Go no longer offers a guess that became a rule, and a read may say so
    /// before the save's own answer comes.
    func testALoadDuringTheSaveStillClearsTheRow() async {
        let rig = await typed("less of #release")
        rig.model.setMark(true, for: Self.personGuess)
        await setUp(rig)
        let gate = HeldGate()
        rig.tower.saveGate = gate
        let press = Task { await rig.model.looksRight(in: .first) }
        await eventually { gate.isHolding }
        rig.tower.setup.guesses = []
        await rig.model.load()
        gate.release()
        let saved = await press.value
        XCTAssertTrue(saved)
        await eventually { rig.store.row == .none }
    }

    /// A mark that became a rule is done: sent again, it would bring back a
    /// rule the owner has removed since.
    func testSavedMarksAreNotSentAgain() async {
        let rig = await typed("less of #release")
        rig.model.setMark(true, for: Self.personGuess)
        await setUp(rig)
        let gate = HeldGate()
        rig.tower.saveGate = gate
        let press = Task { await rig.model.looksRight(in: .first) }
        await eventually { gate.isHolding }
        rig.model.receive(words: "and DEMO-12")
        gate.release()
        _ = await press.value
        await eventually { rig.store.row == .kept(self.kept("less of #release\nand DEMO-12")) }

        rig.model.editWords()
        await setUp(rig)
        XCTAssertEqual(rig.draft.calls.map(\.important), [[Self.mark(Self.personGuess)], []])
    }

    func testAMarkMadeAfterThePressStays() async {
        let rig = await typed("less of #release")
        rig.model.setMark(true, for: Self.personGuess)
        let gate = HeldGate()
        rig.tower.saveGate = gate
        let press = Task { await rig.model.skip() }
        await eventually { gate.isHolding }
        rig.model.setMark(true, for: Self.channelGuess)
        gate.release()
        let saved = await press.value
        XCTAssertTrue(saved)
        XCTAssertNil(rig.model.mark(of: Self.personGuess))
        XCTAssertEqual(rig.model.mark(of: Self.channelGuess), true)
        await eventually {
            rig.store.row == .kept(InboxSetupKept(
                words: "less of #release", important: [Self.mark(Self.channelGuess)], notReally: []))
        }
    }

    /// The row's removal waits for the write on its way, so it lands last.
    func testASaveDuringARowWriteRemovesTheRowLast() async {
        for isSkip in [true, false] {
            let rig = Rig()
            await rig.model.load()
            rig.model.words = "less of #release"
            let gate = HeldGate()
            rig.store.writeGate = gate
            if isSkip { await passHalfASecond(rig) } else { await setUp(rig) }
            await eventually { gate.isHolding }
            let saved = isSkip ? await rig.model.skip() : await rig.model.looksRight(in: .first)
            XCTAssertTrue(saved)
            XCTAssertEqual(rig.store.attempts, 1)
            gate.release()
            await eventually { rig.store.writes.count == 2 }
            XCTAssertEqual(rig.store.writes, [kept("less of #release"), nil])
            XCTAssertEqual(rig.store.row, .none)
        }
    }

    func testLooksRightIsOffWithTooLongWords() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        XCTAssertTrue(rig.model.canLookRight)
        rig.model.receive(words: String(repeating: "a", count: 4_000))
        XCTAssertEqual(rig.model.tooLongLine, Self.tooLong)
        XCTAssertFalse(rig.model.canLookRight)
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertFalse(saved)
        XCTAssertEqual(rig.tower.saves, [])
    }

    func testSaveFailureStaysOnTheCheckScreen() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        rig.tower.nextSaves = [.refused(TowerWriteError(Self.down))]
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertFalse(saved)
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertEqual(rig.model.saveError, Self.down)
        XCTAssertEqual(rig.model.rules, [Self.drafted])
        XCTAssertEqual(rig.model.state, "new")
        XCTAssertTrue(rig.model.canLookRight, "Try Again")
        XCTAssertEqual(rig.store.row, .kept(kept("less of #release")))

        let again = await rig.model.looksRight(in: .first)
        XCTAssertTrue(again)
        XCTAssertNil(rig.model.saveError)
    }

    func testRetrySendsTheSameRequest() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        rig.tower.nextSaves = [.lostAnswer]
        let lost = await rig.model.looksRight(in: .first)
        XCTAssertFalse(lost)
        XCTAssertNotNil(rig.model.saveError)
        await rig.model.load() // the tab was left and opened: a newer revision is known now
        let again = await rig.model.looksRight(in: .first)
        XCTAssertTrue(again)
        XCTAssertEqual(rig.tower.saves.count, 2)
        XCTAssertEqual(rig.tower.saves[0], rig.tower.saves[1], "one key, so not made twice")
        XCTAssertEqual(rig.tower.setup.revision, 2)
    }

    func testChangedListAfterALostAnswer() async {
        let rig = await typed("less of #release")
        rig.draft.answer = .success(InboxSetupDraft(rules: [Self.drafted, Self.draftedProject], wishes: []))
        await setUp(rig)
        rig.tower.nextSaves = [.lostAnswer]
        _ = await rig.model.looksRight(in: .first)
        rig.model.remove(Self.draftedProject)
        XCTAssertNil(rig.model.saveError, "another list, another save")
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertFalse(saved)
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertEqual(rig.model.changedLine, Self.changed)
        XCTAssertNil(rig.model.saveError)
        XCTAssertEqual(rig.model.rules.map(\.key), ["k0", "k1"], "the saved list")
        rig.model.remove(rig.model.rules[1])
        XCTAssertNil(rig.model.changedLine, "gone with the next press")
        let after = await rig.model.looksRight(in: .first)
        XCTAssertTrue(after)
    }

    func testStaleSaveReloadsAndKeepsWords() async {
        let rig = Rig(state: "rules", words: "old", rules: [Self.savedWords])
        await rig.model.load()
        await rig.model.openEdit()
        rig.model.editWords()
        rig.model.words = "less of #release"
        await setUp(rig)
        rig.tower.changeElsewhere(rules: [Self.savedGuess], words: "elsewhere")
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertFalse(saved)
        XCTAssertEqual(rig.model.screen, .check)
        XCTAssertEqual(rig.model.changedLine, Self.changed)
        XCTAssertEqual(rig.model.rules, [Self.savedGuess])
        XCTAssertEqual(rig.model.words, "less of #release", "behind Edit My Words")
        rig.model.editWords()
        XCTAssertNil(rig.model.changedLine)
        XCTAssertEqual(rig.model.words, "less of #release")
    }

    /// The refusal came after the owner had left the screen.
    func testEditShowsARefusalNotToldYet() async {
        let rig = await refusedInTune()
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.changedLine, Self.changed)
        XCTAssertEqual(rig.model.rules, [Self.savedGuess])
        rig.model.sawNews(in: .tune)
        await rig.model.openEdit()
        XCTAssertNil(rig.model.changedLine, "told once")
    }

    func testWordsFromAChatKeepARefusalNotToldYet() async {
        let rig = await refusedInTune()
        rig.model.receive(words: "less of #release")
        XCTAssertEqual(rig.model.changedLine, Self.changed)
        rig.model.sawNews(in: .tune)
        rig.model.words += " and DEMO-12"
        XCTAssertNil(rig.model.changedLine, "gone with the owner's next change")
    }

    func testEditShowsAFailedSaveNotToldYet() async {
        let rig = Rig(state: "rules", words: "old", rules: [Self.savedWords, Self.savedGuess])
        await rig.model.load()
        await rig.model.openEdit()
        rig.model.remove(Self.savedGuess)
        rig.tower.nextSaves = [.refused(TowerWriteError(Self.down))]
        await rig.model.looksRight(in: .tune)
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.saveError, Self.down)
        XCTAssertEqual(rig.model.rules, [Self.savedWords], "the list not saved is still there")
    }

    /// Told in Tune, the first setup has nothing left to say.
    func testARefusalToldInTuneDoesNotHoldTheFirstSetup() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        rig.tower.changeElsewhere(rules: [Self.savedGuess], words: "")
        await rig.model.looksRight(in: .first)
        XCTAssertTrue(rig.model.wasRefused)
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.changedLine, Self.changed)
        rig.model.sawNews(in: .tune)
        XCTAssertFalse(rig.model.wasRefused)
    }

    private func refusedInTune() async -> Rig {
        let rig = Rig(state: "rules", words: "old", rules: [Self.savedWords])
        await rig.model.load()
        await rig.model.openEdit()
        rig.tower.changeElsewhere(rules: [Self.savedGuess], words: "old")
        let saved = await rig.model.looksRight(in: .tune)
        XCTAssertFalse(saved)
        XCTAssertFalse(rig.model.wasRefused, "the first setup knows nothing of it")
        return rig
    }

    func testStaleFirstSaveOpensTheWords() async {
        let rig = await typed("less of #release")
        await setUp(rig)
        rig.tower.changeElsewhere(rules: [], words: "")
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertFalse(saved)
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.model.changedLine, Self.changed)
        XCTAssertEqual(rig.model.words, "less of #release")
        XCTAssertEqual(rig.model.rules, [])
        await setUp(rig)
        let again = await rig.model.looksRight(in: .first)
        XCTAssertTrue(again, "made again on the current revision")
    }

    func testChangedAndThenUnreadableStillSaysSoAfterTryAgain() async {
        let rig = Rig(state: "rules", words: "old", rules: [Self.savedWords])
        await rig.model.load()
        await rig.model.openEdit()
        rig.tower.changeElsewhere(rules: [Self.savedGuess], words: "old")
        rig.tower.getError = TowerWriteError(Self.down)
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertFalse(saved)
        XCTAssertEqual(rig.model.screen, .unreadable(Self.down), "an old list is not shown as the current one")
        rig.tower.getError = nil
        await rig.model.load()
        XCTAssertEqual(rig.model.rules, [Self.savedGuess])
        XCTAssertEqual(rig.model.changedLine, Self.changed)
    }

    /// The clearing keeps the setup's state, words, rules and revision.
    func testSetUpWhilePendingThenCleared() async {
        let rig = await typed("less of #release")
        rig.tower.setup.freshStart = "pending"
        await setUp(rig)
        let saved = await rig.model.looksRight(in: .first)
        XCTAssertTrue(saved)
        rig.tower.setup.freshStart = "done"
        rig.tower.setup.waiting = 0
        await rig.model.load()
        XCTAssertEqual(rig.model.state, "rules")
        XCTAssertEqual(rig.model.savedRules.map(\.label), [Self.drafted.label])
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.rules.map(\.label), [Self.drafted.label])
    }

    // MARK: - Just show what waits for me

    func testSkipSavesSkippedAndNoRules() async {
        let rig = await typed("less of #release")
        let saved = await rig.model.skip()
        XCTAssertTrue(saved)
        XCTAssertEqual(rig.tower.saves, [.init(state: "skipped", words: "less of #release", revision: 1, rules: [])])
        XCTAssertEqual(rig.model.state, "skipped")
        XCTAssertEqual(rig.model.words, "less of #release", "Tune shows them")
        XCTAssertEqual(rig.draft.calls, [])
    }

    func testSkipFailureStaysWithTheReason() async {
        let rig = await typed("less of #release")
        rig.tower.nextSaves = [.refused(TowerWriteError(Self.down))]
        let saved = await rig.model.skip()
        XCTAssertFalse(saved)
        XCTAssertEqual(rig.model.screen, .words)
        XCTAssertEqual(rig.model.saveError, "Couldn't save: \(Self.down)")
        XCTAssertEqual(rig.model.words, "less of #release")
        XCTAssertEqual(rig.store.row, .kept(kept("less of #release")))
        let again = await rig.model.skip()
        XCTAssertTrue(again)
        XCTAssertNil(rig.model.saveError)
    }

    func testSkipWithTooLongWordsKeepsThem() async {
        let long = String(repeating: "a", count: 4_001)
        let rig = Rig(state: "new", words: "saved words")
        await rig.model.load()
        rig.model.words = long
        await passHalfASecond(rig)
        await eventually { rig.store.writes.count == 1 }
        let saved = await rig.model.skip()
        XCTAssertTrue(saved)
        await turns()
        XCTAssertEqual(rig.tower.saves.map(\.words), ["saved words"])
        XCTAssertEqual(rig.store.writes, [kept(long)], "never removed")
        XCTAssertEqual(rig.model.words, long)
        await rig.model.openEdit()
        XCTAssertEqual(rig.model.words, long, "Tune shows them")
    }

    /// Neither the words nor the marks were used, so the row stays whole.
    func testSkipWithTooLongWordsKeepsTheMarks() async {
        let long = String(repeating: "a", count: 4_001)
        let whole = InboxSetupKept(
            words: long, important: [Self.mark(Self.personGuess)], notReally: [Self.mark(Self.channelGuess)])
        let rig = Rig()
        await rig.model.load()
        rig.model.words = long
        rig.model.setMark(true, for: Self.personGuess)
        rig.model.setMark(false, for: Self.channelGuess)
        await passHalfASecond(rig)
        await eventually { rig.store.writes.count == 1 }
        let saved = await rig.model.skip()
        XCTAssertTrue(saved)
        await turns()
        XCTAssertEqual(rig.store.writes, [whole])
        XCTAssertEqual(rig.model.words, long)
        XCTAssertEqual(rig.model.mark(of: Self.personGuess), true)
        XCTAssertEqual(rig.model.mark(of: Self.channelGuess), false)

        rig.model.words = "less"
        await setUp(rig)
        XCTAssertEqual(rig.draft.calls, [.init(words: "less", important: [Self.mark(Self.personGuess)])])
    }

    // MARK: - Quitting

    func testQuitWritesTheLastWords() async {
        let rig = Rig()
        await rig.model.load()
        rig.model.words = "less of #release"
        await rig.model.finishForQuit()
        XCTAssertEqual(rig.store.writes, [kept("less of #release")])
        XCTAssertEqual(rig.clock.now.offset, .zero)
        await rig.model.finishForQuit()
        XCTAssertEqual(rig.store.attempts, 1, "nothing is left to write")

        // An older text on its way: the last one still goes, after it.
        let busy = Rig()
        await busy.model.load()
        let first = HeldGate()
        busy.store.writeGate = first
        busy.model.words = "a"
        await passHalfASecond(busy)
        await eventually { first.isHolding }
        busy.model.words = "ab"
        let quit = Task { await busy.model.finishForQuit() }
        await sleeper(busy, at: .milliseconds(2_500))
        first.release()
        await quit.value
        XCTAssertEqual(busy.store.writes, [kept("a"), kept("ab")])

        // A store that never answers holds the quit for 2 seconds.
        let dead = Rig()
        await dead.model.load()
        let gate = HeldGate()
        dead.store.writeGate = gate
        dead.model.words = "less of #release"
        var ended = false
        let held = Task {
            await dead.model.finishForQuit()
            ended = true
        }
        await sleeper(dead, at: .seconds(2))
        await eventually { gate.isHolding }
        dead.clock.advance(by: .milliseconds(1_999))
        await turns()
        XCTAssertFalse(ended)
        dead.clock.advance(by: .milliseconds(1))
        await held.value
        XCTAssertEqual(dead.store.writes, [])
        gate.release()
    }

    func testQuitDuringTheCallKeepsTheWords() async {
        let rig = Rig()
        await rig.model.load()
        rig.model.words = "less of #release"
        rig.model.setMark(true, for: Self.personGuess)
        let gate = HeldGate()
        rig.draft.gate = gate
        rig.model.setUp()
        await eventually { gate.isHolding }
        await rig.model.finishForQuit()
        gate.release()
        await eventually { rig.draft.answered == 1 }
        XCTAssertEqual(rig.draft.cancelled, 1)

        let next = InboxSetupViewModel(tower: rig.tower, draft: rig.draft, store: rig.store, clock: rig.clock)
        await next.load()
        XCTAssertEqual(next.screen, .words)
        XCTAssertEqual(next.words, "less of #release")
        XCTAssertEqual(next.mark(of: Self.personGuess), true)
        XCTAssertEqual(rig.tower.saves, [])
    }

    // MARK: - Samples

    static func rule(
        _ key: String,
        action: String = "top",
        origin: String = "words",
        senders: [String] = [],
        channels: [String] = [],
        projects: [String] = []
    ) -> InboxRule {
        InboxRule(key: key, action: action, label: "Rule \((senders + channels + projects).joined())", origin: origin,
                  senders: senders, channels: channels, projects: projects, kinds: [], unreadable: false)
    }

    private static let drafted = rule("", action: "fold", channels: ["1:C1"])
    private static let draftedProject = rule("", projects: ["DEMO"])
    private static let savedWords = rule("w1", senders: ["1:U7"])
    private static let savedGuess = rule("g1", origin: "guess", senders: ["1:U8"])
    static let personGuess = InboxGuess(
        kind: "person", id: "1:U1", name: "Colleague B", count: 14, rule: rule("", origin: "guess", senders: ["1:U1"]))
    static let channelGuess = InboxGuess(
        kind: "channel", id: "1:C1", name: "#release", count: 9, rule: rule("", origin: "guess", channels: ["1:C1"]))

    private static func mark(_ guess: InboxGuess) -> InboxSetupMark { InboxSetupMark(kind: guess.kind, id: guess.id) }

    private func kept(_ words: String) -> InboxSetupKept { InboxSetupKept(words: words, important: [], notReally: []) }

    // MARK: - Steps

    /// A first setup with `words` typed and kept; its draft is one rule.
    private func typed(_ words: String) async -> Rig {
        let rig = Rig()
        await rig.model.load()
        rig.model.words = words
        await passHalfASecond(rig)
        await eventually { rig.store.row == .kept(self.kept(words)) }
        return rig
    }

    private func setUp(_ rig: Rig, line: UInt = #line) async {
        let before = rig.draft.answered
        rig.draft.gate = nil
        rig.model.setUp()
        XCTAssertEqual(rig.model.screen, .drafting, line: line)
        await eventually(line: line) { rig.draft.answered > before && rig.model.screen != .drafting }
    }

    /// The model sleeps until `offset`. Fails instead of waiting for ever.
    private func sleeper(_ rig: Rig, at offset: Duration, line: UInt = #line) async {
        await eventually(line: line) { rig.clock.hasSleeper(at: offset) }
    }

    private func passHalfASecond(_ rig: Rig) async {
        await sleeper(rig, at: rig.clock.now.offset + .milliseconds(500))
        rig.clock.advance(by: .milliseconds(500))
    }

    private func eventually(line: UInt = #line, _ condition: () -> Bool) async {
        let held = await settles(condition)
        XCTAssertTrue(held, "it never happened", line: line)
    }

    /// Lets everything already started run, before checking that nothing came.
    private func turns() async {
        for _ in 0..<500 { await Task.yield() }
    }
}

/// The model over its three fakes. The tower behaves as Go's does: a save on
/// an old revision is refused, the same request again is answered once made.
@MainActor
private struct InboxSetupRig {
    let tower: FakeSetupTower
    let draft = FakeSetupDraft()
    let store = FakeWordsStore()
    let clock = TowerTestClock()
    let model: InboxSetupViewModel

    init(state: String = "new", words: String = "", rules: [InboxRule] = []) {
        tower = FakeSetupTower(InboxSetupGetResponse(
            state: state, words: words, revision: 1, freshStart: "done", freshStartAt: 0, waiting: 3, hasData: true,
            rules: rules, guesses: [InboxSetupViewModelTests.personGuess, InboxSetupViewModelTests.channelGuess]))
        model = InboxSetupViewModel(tower: tower, draft: draft, store: store, clock: clock)
    }
}

@MainActor
private final class FakeSetupTower: InboxSetupTower {
    struct Save: Equatable {
        var state: String
        var words: String
        var revision: Int64
        var rules: [InboxRule]
    }

    enum Answer {
        case refused(TowerWriteError)
        /// The save is made and its answer never comes.
        case lostAnswer
    }

    var setup: InboxSetupGetResponse
    var getError: TowerWriteError?
    var getGate: HeldGate?
    var saveGate: HeldGate?
    var nextSaves: [Answer] = []
    var failsReadsAfterASave = false
    private(set) var saves: [Save] = []
    private var lastMade: Save?

    init(_ setup: InboxSetupGetResponse) {
        self.setup = setup
    }

    func get() async throws -> InboxSetupGetResponse {
        let answer = setup
        await getGate?.pass()
        if let getError { throw getError }
        return answer
    }

    func save(state: String, words: String, revision: Int64, rules: [InboxRule]) async throws {
        let request = Save(state: state, words: words, revision: revision, rules: rules)
        saves.append(request)
        let answer = nextSaves.isEmpty ? nil : nextSaves.removeFirst()
        await saveGate?.pass()
        if case .refused(let error) = answer { throw error }
        if request != lastMade {
            guard revision == setup.revision else {
                throw TowerWriteError("The rules changed meanwhile.", code: .changed)
            }
            lastMade = request
            setup.state = state
            setup.words = words
            setup.revision += 1
            if state == "rules" { setup.rules = rules.enumerated().map(Self.keyed) }
        }
        if case .lostAnswer = answer { throw TowerWriteError("No answer") }
        if failsReadsAfterASave { getError = TowerWriteError("No answer") }
    }

    func changeElsewhere(rules: [InboxRule], words: String) {
        setup.rules = rules
        setup.words = words
        setup.revision += 1
    }

    private static func keyed(_ index: Int, _ rule: InboxRule) -> InboxRule {
        var rule = rule
        if rule.key.isEmpty { rule.key = "k\(index)" }
        return rule
    }
}

@MainActor
private final class FakeSetupDraft: InboxSetupDrafting {
    struct Call: Equatable {
        var words: String
        var important: [InboxSetupMark]
    }

    var answer: Result<InboxSetupDraft, InboxSetupDraftError> = .success(InboxSetupDraft(
        rules: [InboxSetupViewModelTests.rule("", action: "fold", channels: ["1:C1"])], wishes: []))
    /// Holds a call past its cancel, as an answer already on its way.
    var gate: HeldGate?
    private(set) var calls: [Call] = []
    private(set) var answered = 0
    private(set) var cancelled = 0

    func draft(words: String, important: [InboxSetupMark]) async throws -> InboxSetupDraft {
        calls.append(Call(words: words, important: important))
        let answer = answer
        await gate?.pass()
        answered += 1
        if Task.isCancelled { cancelled += 1 }
        return try answer.get()
    }
}

@MainActor
private final class FakeWordsStore: InboxSetupWordsStore {
    var row = InboxSetupKeptRead.none
    var readError: TowerWriteError?
    var writeError: TowerWriteError?
    var writeGate: HeldGate?
    private(set) var attempts = 0
    /// The writes that landed, in order.
    private(set) var writes: [InboxSetupKept?] = []

    func read() async throws -> InboxSetupKeptRead {
        if let readError { throw readError }
        return row
    }

    func write(_ kept: InboxSetupKept?) async throws {
        attempts += 1
        await writeGate?.pass()
        if let writeError { throw writeError }
        writes.append(kept)
        row = kept.map(InboxSetupKeptRead.kept) ?? .none
    }
}
