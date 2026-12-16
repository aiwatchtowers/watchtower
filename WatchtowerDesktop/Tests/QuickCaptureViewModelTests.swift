import XCTest
import GRDB
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Canned `watchtower dictate clean --mode idea` stdout envelope — the REAL
/// idea shape (`title`+`body`, `cmd/dictate.go`), for the idea mode quick
/// capture actually dictates in.
private let ideaCleanedEnvelope = Data(#"{"mode":"idea","title":"Idea title","body":"cleaned"}"#.utf8)

// MARK: - QuickCaptureViewModel Tests
//
// Subclasses `MeetingRecorderTestCase` (not a meeting-recorder test itself)
// purely for `isolatedDefaults()`/`waitUntil()` — the same reuse
// `DictationCenterTests` makes, needed here for the M1 regression test below,
// which drives a real `DictationCenter` against the shared fakes.
@MainActor
final class QuickCaptureViewModelTests: MeetingRecorderTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!

    override func setUp() {
        super.setUp()
        do {
            (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        } catch {
            XCTFail("setUp failed: \(error)")
        }
    }

    override func tearDown() {
        TestDatabase.cleanup(path: dbPath)
        super.tearDown()
    }

    // MARK: - save()

    /// The `ideas.create` calls `tower` got, as (kind, title, essence).
    private func creates(_ tower: FakeScreenTower) -> [[String]] {
        tower.calls(.ideasCreate).map { call in
            ["kind", "title", "essence"].map { call.params[$0] as? String ?? "" }
        }
    }

    func testSaveHappyPathSendsIdeasCreate() async throws {
        let vm = QuickCaptureViewModel()
        vm.result = DictationCleanResult(title: "Ship a weekly digest", text: "we should ship a weekly digest email")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":5}"#))

        await vm.save(tower: tower)

        XCTAssertEqual(vm.savedIdeaID, 5)
        XCTAssertNil(vm.error)
        XCTAssertEqual(creates(tower), [["idea", "Ship a weekly digest", "we should ship a weekly digest email"]])
        let ideas = try await dbManager.dbPool.read { try IdeaQueries.fetchList($0, kind: nil, limit: 10) }
        XCTAssertTrue(ideas.isEmpty, "Go writes the idea; the Mac writes nothing")
    }

    /// Queued for the always-on hub (`pending_action`): saved, with no id
    /// to open (0), not the idea 0.
    func testSaveQueuedForTheHubHasNoIdeaToOpen() async throws {
        let vm = QuickCaptureViewModel()
        vm.result = DictationCleanResult(title: "Ship a weekly digest", text: "we should ship a weekly digest email")
        let tower = FakeScreenTower()
        // An id with pending_action is never answered; it proves the VM
        // goes by pending_action, not by the id.
        tower.next(.ideasCreate, .ok(#"{"id":7,"pending_action":2}"#))

        await vm.save(tower: tower)

        XCTAssertEqual(vm.savedIdeaID, 0)
        XCTAssertNil(vm.error)
    }

    func testSaveWithEmptyResultSendsNothingAndSetsError() async throws {
        let vm = QuickCaptureViewModel()
        vm.result = DictationCleanResult(title: nil, text: "")
        let tower = FakeScreenTower()

        await vm.save(tower: tower)

        XCTAssertNil(vm.savedIdeaID)
        XCTAssertNotNil(vm.error)
        XCTAssertTrue(tower.calls.isEmpty)
    }

    func testSaveWithNoResultYetSetsErrorWithoutSending() async throws {
        let vm = QuickCaptureViewModel()
        let tower = FakeScreenTower()

        await vm.save(tower: tower)

        XCTAssertNil(vm.savedIdeaID)
        XCTAssertNotNil(vm.error)
        XCTAssertTrue(tower.calls.isEmpty)
    }

    func testSaveFallsBackToTextPrefixWhenCleanupReturnedNoTitle() async throws {
        let vm = QuickCaptureViewModel()
        let longText = String(repeating: "a", count: 120)
        vm.result = DictationCleanResult(title: nil, text: longText)
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":1}"#))

        await vm.save(tower: tower)

        XCTAssertEqual(creates(tower), [["idea", String(longText.prefix(80)), longText]])
    }

    /// While the tower has not answered, the main actor keeps running, and a
    /// second Save pressed meanwhile sends no second idea.
    func testASecondSaveWhileOneIsPendingSendsNothing() async throws {
        let vm = QuickCaptureViewModel()
        vm.result = DictationCleanResult(title: "Pending", text: "saved while the daemon writes")
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":9}"#))
        let (gate, open) = AsyncStream<Void>.makeStream()
        tower.onOK = { _, _ in for await _ in gate { return } }
        let first = Task { await vm.save(tower: tower) }

        let saving = await settles { vm.isSaving }
        XCTAssertTrue(saving)
        await vm.save(tower: tower)
        XCTAssertNil(vm.savedIdeaID, "nothing landed before the answer")
        open.yield()
        await first.value

        XCTAssertNil(vm.error)
        XCTAssertEqual(vm.savedIdeaID, 9)
        XCTAssertFalse(vm.isSaving)
        XCTAssertEqual(tower.calls(.ideasCreate).count, 1, "the second Save during the pending one sent nothing")
    }

    // MARK: - saveRaw() (M2 fix round: the failed-state "never lose the speech" fallback)

    func testSaveRawInsertsLastRawWithPrefixTitle() async throws {
        let defaults = try isolatedDefaults()
        defaults.set("en", forKey: "transcription.forceLang")
        let recorder = FakeMicRecorder()
        let runner = FakeCLIRunner(stdout: Data(), error: StubCleanupError())
        let center = DictationCenter(
            recorderFactory: { recorder },
            engineFactory: { _ in TestTranscriber(ScriptedEngine(texts: ["said something before it failed"]), supportsLive: true) },
            runnerResolver: { runner },
            defaults: defaults,
            engineIdleTTL: .seconds(900)
        )

        let vm = QuickCaptureViewModel()
        vm.start(center: center)
        await waitUntil("recording") { center.phase == .recording }
        recorder.emit([Float](repeating: 0.1, count: 1_600))
        vm.stop()
        await waitUntil("failed") {
            if case .failed = center.phase { return true }
            return false
        }

        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":3}"#))
        await vm.saveRaw(tower: tower)

        XCTAssertEqual(vm.savedIdeaID, 3)
        XCTAssertEqual(creates(tower), [["idea", String("said something before it failed".prefix(80)),
                                         "said something before it failed"]])
    }

    func testSaveRawWithNothingCapturedSetsErrorWithoutInserting() async throws {
        let vm = QuickCaptureViewModel()

        let tower = FakeScreenTower()
        await vm.saveRaw(tower: tower)

        XCTAssertNil(vm.savedIdeaID)
        XCTAssertNotNil(vm.error)
        XCTAssertTrue(tower.calls.isEmpty)
    }

    // MARK: - M1 fix-round regression: ownership gate on stop()/cancel()

    /// Closing the quick-capture window while ANOTHER surface (a different
    /// `DictationButton`, in practice) is dictating must never kill that
    /// dictation. `QuickCaptureViewModel.start` loses the race to
    /// `DictationCenter`'s single-slot exclusivity — `ownsCapture` must
    /// reflect that, and `stop()`/`cancel()` must both no-op rather than
    /// reaching into a capture this VM does not own.
    func testCancelDoesNotTouchAnotherActiveDictation() async throws {
        let defaults = try isolatedDefaults()
        defaults.set("en", forKey: "transcription.forceLang")
        let recorder = FakeMicRecorder()
        let runner = FakeCLIRunner(stdout: ideaCleanedEnvelope)
        let center = DictationCenter(
            recorderFactory: { recorder },
            engineFactory: { _ in TestTranscriber(ScriptedEngine(texts: ["other field's speech"]), supportsLive: true) },
            runnerResolver: { runner },
            defaults: defaults,
            engineIdleTTL: .seconds(900)
        )

        var otherResult: DictationCleanResult?
        center.start(targetID: "other-field", mode: .idea, onLiveText: { _ in }, onResult: { otherResult = $0 })
        await waitUntil("other dictation recording") { center.phase == .recording }

        let vm = QuickCaptureViewModel()
        vm.start(center: center)

        XCTAssertFalse(vm.ownsCapture, "quick capture must not have won an already-held shared slot")
        XCTAssertEqual(center.activeTargetID, "other-field")
        XCTAssertEqual(vm.state, .unavailable)

        vm.cancel() // the window-close path — must be a no-op here
        vm.stop()   // belt-and-braces: neither control may reach the other capture

        XCTAssertEqual(center.activeTargetID, "other-field", "the other dictation's ownership must be untouched")
        XCTAssertEqual(center.phase, .recording, "cancel()/stop() from a non-owning quick capture must not touch it")

        recorder.emit([Float](repeating: 0.1, count: 1_600))
        center.stop()
        await waitUntil("other result delivered") { otherResult != nil }

        XCTAssertEqual(otherResult, DictationCleanResult(title: "Idea title", text: "cleaned"),
                       "the other dictation must still complete normally")
    }

    /// The owning case, as a control: quick capture's own cancel() DOES stop
    /// its own capture, so the gate above isn't just permanently disabling
    /// the controls.
    func testCancelStopsOwnCapture() async throws {
        let defaults = try isolatedDefaults()
        let recorder = FakeMicRecorder()
        let center = DictationCenter(
            recorderFactory: { recorder },
            engineFactory: { _ in TestTranscriber(ScriptedEngine(texts: []), supportsLive: true) },
            runnerResolver: { FakeCLIRunner() },
            defaults: defaults,
            engineIdleTTL: .seconds(900)
        )

        let vm = QuickCaptureViewModel()
        vm.start(center: center)
        await waitUntil("recording") { center.phase == .recording }
        XCTAssertTrue(vm.ownsCapture)

        vm.cancel()

        XCTAssertEqual(center.phase, .idle)
        XCTAssertNil(center.activeTargetID)
    }

    /// The ownership gate extends to the Task-7 pause controls: `pause()`/
    /// `resume()` from a quick capture that never won the shared slot must
    /// never touch the capture that DID win it (the same M1 rule `stop()`/
    /// `cancel()` follow above).
    func testPauseAndResumeAreNoOpsWithoutOwnership() async throws {
        let defaults = try isolatedDefaults()
        defaults.set("en", forKey: "transcription.forceLang")
        let recorder = FakeMicRecorder()
        let center = DictationCenter(
            recorderFactory: { recorder },
            engineFactory: { _ in TestTranscriber(ScriptedEngine(texts: ["other field's speech"]), supportsLive: true) },
            runnerResolver: { FakeCLIRunner(stdout: ideaCleanedEnvelope) },
            defaults: defaults,
            engineIdleTTL: .seconds(900)
        )

        center.start(targetID: "other-field", mode: .idea, onLiveText: { _ in }, onResult: { _ in })
        await waitUntil("other dictation recording") { center.phase == .recording }

        let vm = QuickCaptureViewModel()
        vm.start(center: center)
        XCTAssertFalse(vm.ownsCapture, "quick capture must not have won an already-held shared slot")

        vm.pause()
        XCTAssertEqual(center.phase, .recording,
                       "pause() from a non-owning quick capture must not pause the other capture")

        center.pause()
        vm.resume()
        XCTAssertEqual(center.phase, .paused,
                       "resume() from a non-owning quick capture must not resume the other capture")

        center.cancel()
    }

    /// The owning case, as a control: quick capture's own pause()/resume() DO
    /// drive its own capture through `.paused` and back.
    func testPauseAndResumeControlOwnCapture() async throws {
        let defaults = try isolatedDefaults()
        let recorder = FakeMicRecorder()
        let center = DictationCenter(
            recorderFactory: { recorder },
            engineFactory: { _ in TestTranscriber(ScriptedEngine(texts: []), supportsLive: true) },
            runnerResolver: { FakeCLIRunner() },
            defaults: defaults,
            engineIdleTTL: .seconds(900)
        )

        let vm = QuickCaptureViewModel()
        vm.start(center: center)
        await waitUntil("recording") { center.phase == .recording }
        XCTAssertTrue(vm.ownsCapture)

        vm.pause()
        XCTAssertEqual(center.phase, .paused)
        XCTAssertEqual(vm.state, .paused)

        vm.resume()
        XCTAssertEqual(center.phase, .recording)
        XCTAssertEqual(vm.state, .recording)

        vm.cancel()
    }

    // MARK: - m5 (final review): scene reuse must not show a stale outcome

    /// A reopened Quick Capture window reuses the scene (and can reuse the
    /// VM): `start()` must clear the previous run's outcome, or a stale
    /// "Saved ✓" renders over a hot mic.
    func testStartResetsStaleOutcomeFromAPreviousRun() async throws {
        let defaults = try isolatedDefaults()
        let center = DictationCenter(
            recorderFactory: { FakeMicRecorder() },
            engineFactory: { _ in TestTranscriber(ScriptedEngine(texts: []), supportsLive: true) },
            runnerResolver: { FakeCLIRunner() },
            defaults: defaults,
            engineIdleTTL: .seconds(900)
        )

        let vm = QuickCaptureViewModel()
        vm.result = DictationCleanResult(title: nil, text: "stale")
        vm.savedIdeaID = 7
        vm.error = "stale error"
        vm.liveText = "stale live"

        vm.start(center: center)

        XCTAssertNil(vm.result)
        XCTAssertNil(vm.savedIdeaID)
        XCTAssertNil(vm.error)
        XCTAssertEqual(vm.liveText, "")
        // Listening starts synchronously now (the mic is hot while the engine
        // loads), so a fresh start renders the capture immediately.
        XCTAssertEqual(vm.state, .recording, "a fresh start must render the capture, not the previous outcome")

        vm.cancel()
    }

    // MARK: - QuickCaptureState.derive() (M2 fix round: pure state derivation)

    func testDeriveStateSavedWinsOverEverythingElse() {
        let state = QuickCaptureState.derive(
            ownsCapture: false, phase: .idle, lastRaw: nil,
            result: DictationCleanResult(title: nil, text: "ignored"), savedIdeaID: 42
        )
        XCTAssertEqual(state, .saved(42))
    }

    func testDeriveStateResultReadyWinsEvenAfterOwnershipIsGone() {
        // Once onResult fires, DictationCenter has already reset
        // activeTargetID/phase to idle — the result must still render.
        let result = DictationCleanResult(title: "T", text: "hi")
        let state = QuickCaptureState.derive(ownsCapture: false, phase: .idle, lastRaw: nil, result: result, savedIdeaID: nil)
        XCTAssertEqual(state, .resultReady(result))
    }

    func testDeriveStateUnavailableWhenNotOwning() {
        let state = QuickCaptureState.derive(ownsCapture: false, phase: .recording, lastRaw: nil, result: nil, savedIdeaID: nil)
        XCTAssertEqual(state, .unavailable)
    }

    func testDeriveStateRecordingWhileOwningAndPhaseRecording() {
        let state = QuickCaptureState.derive(ownsCapture: true, phase: .recording, lastRaw: nil, result: nil, savedIdeaID: nil)
        XCTAssertEqual(state, .recording)
    }

    func testDeriveStateLoadingWhileOwningWithPhaseStillIdle() {
        let state = QuickCaptureState.derive(ownsCapture: true, phase: .idle, lastRaw: nil, result: nil, savedIdeaID: nil)
        XCTAssertEqual(state, .loading)
    }

    /// `.stopping` (stop pressed, transcription finishing) has its own
    /// dedicated state — the window shows "Transcribing…", not "Cleaning up…".
    func testDeriveStateStoppingWhilePhaseStopping() {
        let state = QuickCaptureState.derive(ownsCapture: true, phase: .stopping, lastRaw: nil, result: nil, savedIdeaID: nil)
        XCTAssertEqual(state, .stopping)
    }

    func testDeriveStatePausedWhileOwningAndPhasePaused() {
        let state = QuickCaptureState.derive(ownsCapture: true, phase: .paused, lastRaw: nil, result: nil, savedIdeaID: nil)
        XCTAssertEqual(state, .paused)
    }

    func testDeriveStateUnavailableWhenNotOwningEvenWhilePaused() {
        let state = QuickCaptureState.derive(ownsCapture: false, phase: .paused, lastRaw: nil, result: nil, savedIdeaID: nil)
        XCTAssertEqual(state, .unavailable)
    }

    func testDeriveStateResultReadyWinsOverPausedPhase() {
        let result = DictationCleanResult(title: "T", text: "hi")
        let state = QuickCaptureState.derive(ownsCapture: true, phase: .paused, lastRaw: nil, result: result, savedIdeaID: nil)
        XCTAssertEqual(state, .resultReady(result))
    }

    func testDeriveStateSavedWinsOverPausedPhase() {
        let state = QuickCaptureState.derive(
            ownsCapture: true, phase: .paused, lastRaw: nil,
            result: DictationCleanResult(title: nil, text: "ignored"), savedIdeaID: 42
        )
        XCTAssertEqual(state, .saved(42))
    }

    func testDeriveStateCleaningWhilePhaseCleaning() {
        let state = QuickCaptureState.derive(ownsCapture: true, phase: .cleaning, lastRaw: nil, result: nil, savedIdeaID: nil)
        XCTAssertEqual(state, .cleaning)
    }

    /// The M2 bug this fixes: a failed dictation used to render as an
    /// eternal "Listening…" because the view never read `center.phase` at
    /// all. `.failed` must carry both the message AND whatever `lastRaw`
    /// there is, so the failed state can offer to save it.
    func testDeriveStateFailedCarriesMessageAndRaw() {
        let state = QuickCaptureState.derive(
            ownsCapture: true, phase: .failed("cleanup failed — raw text kept"),
            lastRaw: "said something", result: nil, savedIdeaID: nil
        )
        XCTAssertEqual(state, .failed(message: "cleanup failed — raw text kept", raw: "said something"))
    }

    func testDeriveStateFailedWithNoRawWhenNothingWasTranscribed() {
        let state = QuickCaptureState.derive(
            ownsCapture: true, phase: .failed("microphone failed to start"),
            lastRaw: nil, result: nil, savedIdeaID: nil
        )
        XCTAssertEqual(state, .failed(message: "microphone failed to start", raw: nil))
    }
}

/// `stop()`/cancel-path cleanup failing to reach the CLI — distinct from a
/// generic error so a test failure message can't be confused with a real
/// `CLIRunnerError` (the `DictationCenterTests` precedent).
private struct StubCleanupError: Error {}
