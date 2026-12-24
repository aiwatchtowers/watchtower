import XCTest
import GRDB
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

// MARK: - IdeasViewModel Tests

@MainActor
final class IdeasViewModelTests: XCTestCase {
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

    // MARK: - load()

    func testLoadSplitsReviewVsRegistry() throws {
        try dbManager.dbPool.write { db in
            try TestDatabase.insertIdea(db, title: "Proposed", status: "proposed")
            try TestDatabase.insertIdea(db, title: "Active, settled", status: "active")
            try TestDatabase.insertIdea(db, title: "Rejected but flagged", status: "rejected", needsReview: true)
        }

        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()

        XCTAssertEqual(Set(vm.reviewItems.map(\.title)), ["Proposed", "Rejected but flagged"])
        XCTAssertEqual(vm.registryItems.map(\.title), ["Active, settled"])
        XCTAssertNil(vm.errorMessage)
    }

    func testLoadOnEmptyDBYieldsEmptyLists() throws {
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()

        XCTAssertTrue(vm.reviewItems.isEmpty)
        XCTAssertTrue(vm.registryItems.isEmpty)
        XCTAssertNil(vm.errorMessage)
    }

    // MARK: - approve()

    func testApproveMovesItemOutOfReviewAndKeepsSelectionValid() async throws {
        let id = try await dbManager.dbPool.write {
            try TestDatabase.insertIdea($0, title: "Proposed", status: "proposed")
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()
        let idea = try XCTUnwrap(vm.reviewItems.first)
        vm.select(idea.id)

        await vm.approve(idea)

        XCTAssertTrue(vm.reviewItems.isEmpty)
        XCTAssertEqual(vm.registryItems.map(\.id), [Int(id)])
        XCTAssertEqual(vm.registryItems.first?.status, .active)
        XCTAssertEqual(vm.selectedID, Int(id))
        XCTAssertNil(vm.errorMessage)
    }

    func testApproveOnUnselectedItemLeavesSelectionAlone() async throws {
        let (selectedIdeaID, otherID) = try await dbManager.dbPool.write { db -> (Int64, Int64) in
            let selected = try TestDatabase.insertIdea(db, title: "Selected", status: "proposed")
            let other = try TestDatabase.insertIdea(db, title: "Other", status: "proposed")
            return (selected, other)
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()
        vm.select(Int(selectedIdeaID))
        let other = try XCTUnwrap(vm.reviewItems.first { $0.id == Int(otherID) })

        await vm.approve(other)

        XCTAssertEqual(vm.selectedID, Int(selectedIdeaID))
        XCTAssertEqual(vm.reviewItems.map(\.id), [Int(selectedIdeaID)])
    }

    // MARK: - reject() / drop() / reverse()

    func testRejectSetsStatusRejected() async throws {
        let id = try await dbManager.dbPool.write {
            try TestDatabase.insertIdea($0, status: "proposed")
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()
        let idea = try XCTUnwrap(vm.reviewItems.first)

        await vm.reject(idea)

        let all = vm.registryItems + vm.reviewItems
        XCTAssertEqual(all.first { $0.id == Int(id) }?.status, .rejected)
    }

    func testDropSetsStatusDropped() async throws {
        let id = try await dbManager.dbPool.write {
            try TestDatabase.insertIdea($0, status: "active")
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()
        let idea = try XCTUnwrap(vm.registryItems.first)

        await vm.drop(idea)

        XCTAssertEqual(vm.registryItems.first { $0.id == Int(id) }?.status, .dropped)
    }

    // MARK: - createManual()

    func testCreateManualAddsAnActiveOwnerIdeaToTheRegistry() async throws {
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()

        let newID = await vm.createManual(kind: "idea", title: "Ship it", essence: "Because it's ready")

        XCTAssertNotNil(newID)
        XCTAssertEqual(vm.registryItems.map(\.title), ["Ship it"])
        XCTAssertEqual(vm.registryItems.first?.status, .active)
        XCTAssertNil(vm.errorMessage)
    }

    // MARK: - decisions excluded (Ideas tab narrows to ideas & notes)

    /// The Ideas tab is ideas/notes only now — decisions live in the
    /// separate Decisions ledger (Task 10). On the default Ideas segment, a
    /// decision must show up in neither the review queue nor the browsable
    /// registry, regardless of its status.
    func testDecisionsExcludedFromReviewAndRegistry() throws {
        try dbManager.dbPool.write { db in
            try TestDatabase.insertIdea(db, kind: "decision", title: "Proposed decision", status: "proposed")
            try TestDatabase.insertIdea(db, kind: "decision", title: "Active decision", status: "active")
            try TestDatabase.insertIdea(db, kind: "idea", title: "An idea", status: "proposed")
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)

        vm.load()

        XCTAssertEqual(vm.reviewItems.map(\.title), ["An idea"])
        XCTAssertTrue(vm.registryItems.isEmpty)
        XCTAssertNil(vm.errorMessage)
    }

    /// Queued for the always-on hub (`pending_action`): accepted
    /// (`queuedID`), nothing selected, no error.
    func testCreateManualQueuedForTheHubSelectsNothing() async throws {
        let tower = FakeScreenTower()
        tower.next(.ideasCreate, .ok(#"{"id":0,"pending_action":4}"#))
        let vm = IdeasViewModel(dbManager: dbManager, tower: tower)
        vm.load()

        let newID = await vm.createManual(kind: "note", title: "A note", essence: "typed by the owner")

        XCTAssertEqual(newID, IdeasViewModel.queuedID)
        XCTAssertNil(vm.selectedID)
        XCTAssertEqual(vm.kindMode, "idea")
        XCTAssertNil(vm.errorMessage)
    }

    func testCreateManual_SwitchesSegmentAndSelects() async throws {
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()
        XCTAssertEqual(vm.kindMode, "idea")

        let newIDRow = await vm.createManual(kind: "note", title: "A note", essence: "typed by the owner")
        let newID = try XCTUnwrap(newIDRow)

        XCTAssertEqual(vm.kindMode, "note", "the new entry's segment must be the visible one")
        XCTAssertEqual(vm.selectedID, newID)
        XCTAssertEqual(vm.registryItems.map(\.title), ["A note"])
    }

    func testCreateManualIdeaSwitchesBackFromTheNotesSegment() async throws {
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.kindMode = "note"
        vm.load()

        let newIDRow = await vm.createManual(kind: "idea", title: "An idea", essence: "typed by the owner")
        let newID = try XCTUnwrap(newIDRow)

        XCTAssertEqual(vm.kindMode, "idea")
        XCTAssertEqual(vm.selectedID, newID)
        XCTAssertEqual(vm.registryItems.map(\.title), ["An idea"])
    }

    /// The Decisions ledger creates through this same VM; a decision has no
    /// segment on the Ideas tab, so creating one must leave it where it was.
    func testCreateManualDecisionLeavesSegmentAlone() async throws {
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()

        let result = await vm.createManual(kind: "decision", title: "Use SQLite", essence: "simple")
        XCTAssertNotNil(result)

        XCTAssertEqual(vm.kindMode, "idea")
    }

    // MARK: - kindMode (Ideas | Notes segments)

    /// The segment scopes BOTH lists — a flagged note is reviewed under Notes,
    /// not mixed into the Ideas queue.
    func testKindMode_FiltersReviewAndRegistry() throws {
        try dbManager.dbPool.write { db in
            try TestDatabase.insertIdea(db, kind: "idea", title: "Proposed idea", status: "proposed")
            try TestDatabase.insertIdea(db, kind: "idea", title: "Active idea", status: "active")
            try TestDatabase.insertIdea(db, kind: "note", title: "Proposed note", status: "proposed")
            try TestDatabase.insertIdea(db, kind: "note", title: "Active note", status: "active")
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)

        vm.load()
        XCTAssertEqual(vm.reviewItems.map(\.title), ["Proposed idea"])
        XCTAssertEqual(vm.registryItems.map(\.title), ["Active idea"])

        vm.kindMode = "note"
        vm.load()
        XCTAssertEqual(vm.reviewItems.map(\.title), ["Proposed note"])
        XCTAssertEqual(vm.registryItems.map(\.title), ["Active note"])

        XCTAssertEqual(vm.totalCount, 4, "the whole-registry count ignores the segment")
        XCTAssertEqual(vm.reviewCounts, ["idea": 1, "note": 1],
                       "each segment's label counts its own queue, whichever segment is open")
    }

    // MARK: - deleteIdea()

    func testDeleteIdea_ReloadsAndMovesSelection() async throws {
        let (doomedID, survivorID) = try await dbManager.dbPool.write { db -> (Int64, Int64) in
            let doomed = try TestDatabase.insertIdea(db, title: "Throw this away", status: "active")
            try TestDatabase.insertIdeaMention(db, ideaID: doomed, quote: "said once")
            let survivor = try TestDatabase.insertIdea(db, title: "Keep this", status: "active")
            return (doomed, survivor)
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()
        let doomed = try XCTUnwrap(vm.registryItems.first { $0.id == Int(doomedID) })
        vm.select(doomed.id)

        await vm.deleteIdea(doomed)

        XCTAssertNil(vm.errorMessage)
        XCTAssertEqual(vm.registryItems.map(\.title), ["Keep this"])
        XCTAssertEqual(vm.selectedID, Int(survivorID), "selection moves off the deleted idea")

        let gone = try await dbManager.dbPool.read { try IdeaQueries.fetchOne($0, id: Int(doomedID)) }
        XCTAssertNil(gone)
        let mentions = try await dbManager.dbPool.read { try IdeaQueries.fetchMentions($0, ideaID: Int(doomedID)) }
        XCTAssertTrue(mentions.isEmpty)
    }

    /// Deleting a merge survivor takes its husks with it, so the review queue
    /// and registry can't be left showing rows whose survivor is gone.
    func testDeleteIdea_TakesMergedChildrenWithIt() async throws {
        let (survivorID, mergedID) = try await dbManager.dbPool.write { db -> (Int64, Int64) in
            let survivor = try TestDatabase.insertIdea(db, title: "Canonical", status: "active")
            let merged = try TestDatabase.insertIdea(
                db, title: "Merged away", status: "merged", mergedIntoID: Int(survivor))
            return (survivor, merged)
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()
        let survivor = try XCTUnwrap(vm.registryItems.first { $0.id == Int(survivorID) })

        await vm.deleteIdea(survivor)

        XCTAssertNil(vm.errorMessage)
        XCTAssertTrue(vm.registryItems.isEmpty, "both the survivor and its husk are gone from the list")
        let row = try await dbManager.dbPool.read { try IdeaQueries.fetchOne($0, id: Int(mergedID)) }
        XCTAssertNil(row)
        XCTAssertEqual(vm.totalCount, 0)
    }

    // MARK: - convertToTarget()

    func testConvertToTargetCreatesTargetAndMarksIdeaConverted() async throws {
        let ideaID = try await dbManager.dbPool.write {
            try TestDatabase.insertIdea($0, title: "Adopt the new onboarding flow", essence: "Cuts drop-off", status: "active")
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()
        let idea = try XCTUnwrap(vm.registryItems.first)

        let targetID = await vm.convertToTarget(idea)

        let newTargetID = try XCTUnwrap(targetID)
        XCTAssertNil(vm.errorMessage)
        let target = try await dbManager.dbPool.read { try TargetQueries.fetchByID($0, id: newTargetID) }
        XCTAssertEqual(target?.text, "Adopt the new onboarding flow")
        XCTAssertEqual(target?.sourceType, "idea")
        XCTAssertEqual(target?.sourceID, String(ideaID))

        let convertedIdea = try await dbManager.dbPool.read { try IdeaQueries.fetchOne($0, id: Int(ideaID)) }
        XCTAssertEqual(convertedIdea?.status, .converted)
        XCTAssertEqual(convertedIdea?.convertedTargetID, newTargetID)
    }

    // MARK: - IDEA-04 reachability

    /// A rejected idea the consolidator flagged `needs_review` shows up in the
    /// review queue. The owner must have an action that gets it back OUT —
    /// "Activate" is the one the detail pane offers for `rejected`/`dropped`.
    /// Without it the item is stuck in "For review" permanently.
    func testIdeas04_ResurfacedRejectedIdeaLeavesReviewQueueViaActivate() async throws {
        let ideaID = try await dbManager.dbPool.write {
            try TestDatabase.insertIdea($0, title: "Weekly metrics email", status: "rejected",
                                        needsReview: true, reviewReason: "brought up again: slack C1|1.1")
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()

        XCTAssertEqual(vm.reviewItems.map(\.title), ["Weekly metrics email"],
                       "a resurfaced rejected idea starts in the review queue")
        let flagged = try XCTUnwrap(vm.reviewItems.first)

        await vm.activate(flagged)

        XCTAssertNil(vm.errorMessage)
        XCTAssertTrue(vm.reviewItems.isEmpty, "the owner's action must clear it out of the review queue")
        XCTAssertEqual(vm.registryItems.map(\.title), ["Weekly metrics email"])

        let idea = try await dbManager.dbPool.read { try IdeaQueries.fetchOne($0, id: Int(ideaID)) }
        XCTAssertEqual(idea?.status, .active)
        XCTAssertEqual(idea?.needsReview, false)
    }

    /// The same reachability, via the other action `rejected`/`dropped` offers.
    func testIdeas04_ResurfacedDroppedIdeaLeavesReviewQueueViaMerge() async throws {
        let (droppedID, survivorID) = try await dbManager.dbPool.write { db -> (Int64, Int64) in
            let dropped = try TestDatabase.insertIdea(db, title: "Dropped idea", status: "dropped",
                                                      needsReview: true, reviewReason: "brought up again: jira WT-1")
            let survivor = try TestDatabase.insertIdea(db, title: "Canonical idea", status: "active")
            return (dropped, survivor)
        }
        let vm = IdeasViewModel(dbManager: dbManager, tower: dbManager.fakeTower)
        vm.load()
        let flagged = try XCTUnwrap(vm.reviewItems.first { $0.id == Int(droppedID) })

        await vm.merge(flagged, into: Int(survivorID))

        XCTAssertNil(vm.errorMessage)
        XCTAssertTrue(vm.reviewItems.isEmpty)

        let idea = try await dbManager.dbPool.read { try IdeaQueries.fetchOne($0, id: Int(droppedID)) }
        XCTAssertEqual(idea?.status, .merged)
        XCTAssertEqual(idea?.needsReview, false)
    }

    // MARK: - startBackfill()

    /// `watchtower ideas mine --from --to` writes new idea rows directly to
    /// the DB; GRDB's in-process observation can't see a separate process's
    /// writes, so a successful run must explicitly reload.
    func testStartBackfillSuccessSetsSummaryClearsFlagAndReloadsList() async throws {
        let runner = FakeCLIRunner(stdout: Data(#"{"proposed":5,"cycles":2,"mentions_deduped":1}"#.utf8))
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)
        XCTAssertTrue(vm.reviewItems.isEmpty)

        _ = try await dbManager.dbPool.write { db in
            try TestDatabase.insertIdea(db, title: "Mined idea", status: "proposed")
        }

        await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date())

        XCTAssertFalse(vm.isBackfilling)
        XCTAssertEqual(vm.backfillSummary, "Proposed 5 ideas (2 cycles, 1 duplicates skipped)")
        XCTAssertNil(vm.backfillError)
        XCTAssertEqual(vm.reviewItems.map(\.title), ["Mined idea"], "success reloads the list")
        XCTAssertEqual(runner.invocations.count, 1)
        XCTAssertEqual(runner.invocations.first.map { Array($0.prefix(2)) }, ["ideas", "mine"])
    }

    func testStartBackfillFailureSetsErrorNotSummary() async {
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "boom"))
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)

        await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date())

        XCTAssertFalse(vm.isBackfilling)
        XCTAssertNil(vm.backfillSummary)
        XCTAssertEqual(vm.backfillError, "watchtower exited with error: boom")
    }

    /// SB6: the CLI can fail (nonzero exit, or a malformed final envelope)
    /// AFTER already committing ideas to the DB mid-run, so every terminal
    /// path — not just success — must reload, or newly-mined ideas would
    /// stay invisible until the next unrelated reload.
    func testStartBackfillFailureStillReloadsList() async throws {
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "boom"))
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)
        _ = try await dbManager.dbPool.write { db in
            try TestDatabase.insertIdea(db, title: "Committed before the failure", status: "proposed")
        }

        await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date())

        XCTAssertEqual(vm.reviewItems.map(\.title), ["Committed before the failure"])
    }

    func testStartBackfillMalformedOutputStillReloadsList() async throws {
        let runner = FakeCLIRunner(stdout: Data("not json at all".utf8))
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)
        _ = try await dbManager.dbPool.write { db in
            try TestDatabase.insertIdea(db, title: "Committed before the parse failure", status: "proposed")
        }

        await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date())

        XCTAssertEqual(vm.reviewItems.map(\.title), ["Committed before the parse failure"])
    }

    /// SB5: GB9 on the Go side emits {"disabled":true} on the backfill path
    /// when ideas.enabled=false, instead of the usual proposed/cycles
    /// envelope. That must not read as an opaque parse failure.
    func testStartBackfillDisabledRegistrySetsActionableError() async {
        let runner = FakeCLIRunner(stdout: Data(#"{"disabled":true}"#.utf8))
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)

        await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date())

        XCTAssertFalse(vm.isBackfilling)
        XCTAssertNil(vm.backfillSummary)
        XCTAssertEqual(vm.backfillError, "The ideas registry is disabled in Settings.")
    }

    /// SB8: `internal/ideas/lock.go`'s alreadyMiningError names the lock
    /// file's absolute path — fine on a terminal, a path leak in a
    /// user-facing dialog. The lock-held case must map to a plain message
    /// naming neither the path nor an internal detail.
    func testStartBackfillLockHeldErrorIsFriendlyAndDoesNotLeakThePath() async {
        let stderr = "ideas: the daemon is mining right now (/Users/owner/Library/Application Support/Watchtower/ideas_backfill.lock)"
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: stderr))
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)

        await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date())

        XCTAssertEqual(vm.backfillError, "Another mining run is in progress (daemon or CLI). Try again later.")
    }

    func testStartBackfillMalformedOutputSetsErrorNotCrash() async {
        let runner = FakeCLIRunner(stdout: Data("not json at all".utf8))
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)

        await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date())

        XCTAssertFalse(vm.isBackfilling)
        XCTAssertNil(vm.backfillSummary)
        XCTAssertNotNil(vm.backfillError)
    }

    /// A second `startBackfill` while one is already in flight must not
    /// invoke the CLI again — guarded synchronously before the first await,
    /// so the check can't race the in-flight run.
    func testStartBackfillDoubleStartIsGuarded() async {
        let blocking = FakeCLIRunner()
        blocking.blockUntilCancelled = true
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: blocking)

        let firstTask = Task { await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date()) }
        await waitUntil("the first run to reach the CLI") { blocking.invocations.count == 1 }
        XCTAssertTrue(vm.isBackfilling)

        await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date())
        XCTAssertEqual(blocking.invocations.count, 1, "the guarded call must not invoke the CLI a second time")

        firstTask.cancel()
        await firstTask.value
        XCTAssertFalse(vm.isBackfilling)
    }

    // MARK: - cancelBackfill() (SB4)

    /// The VM must retain the Task it starts (so a Cancel button in the
    /// sheet has something to cancel) and settle to a clean, specific state:
    /// isBackfilling clears, backfillError reads "Cancelled" (not a raw
    /// CancellationError description), and no summary from the aborted run
    /// appears. ProcessCLIRunner's cancellation handler sends SIGTERM to the
    /// CLI child, which the Go wave's GB8 now handles as a real interrupt
    /// (release the backfill lock, restore floors) rather than an orphaned
    /// process — see startBackfill's catch-branch comment.
    func testCancelBackfillSettlesStateAsCancelled() async {
        let blocking = FakeCLIRunner()
        blocking.blockUntilCancelled = true
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: blocking)

        vm.startBackfillTask(from: Date(timeIntervalSince1970: 0), to: Date())
        await untilObserved { vm.isBackfilling }
        XCTAssertTrue(vm.isBackfilling)

        vm.cancelBackfill()
        await untilObserved { !vm.isBackfilling }

        XCTAssertFalse(vm.isBackfilling)
        XCTAssertEqual(vm.backfillError, "Cancelled")
        XCTAssertNil(vm.backfillSummary)
        XCTAssertNil(vm.backfillStartedAt)
    }

    /// CI flake fix: cancellation can race the CLI's own completion — the
    /// runner may hand back perfectly valid, parseable data around the same
    /// moment Cancel is pressed. That must still read as "Cancelled", not a
    /// parsed (or parse-failed) result — cancellation is authoritative,
    /// checked BEFORE any envelope parsing is attempted, not inferred only
    /// from whether the runner happened to throw.
    func testCancelBackfillReadsAsCancelledEvenWhenRunnerReturnsDataInstead() async {
        let runner = FakeCLIRunner(stdout: Data(#"{"proposed":9,"cycles":1,"mentions_deduped":0}"#.utf8))
        runner.blockUntilCancelled = true
        runner.returnDataOnCancelInsteadOfThrowing = true
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)

        vm.startBackfillTask(from: Date(timeIntervalSince1970: 0), to: Date())
        await untilObserved { vm.isBackfilling }
        XCTAssertTrue(vm.isBackfilling)

        vm.cancelBackfill()
        await untilObserved { !vm.isBackfilling }

        XCTAssertFalse(vm.isBackfilling)
        XCTAssertEqual(vm.backfillError, "Cancelled")
        XCTAssertNil(vm.backfillSummary, "a cancelled run must never surface a summary, even if the CLI finished around the same moment")
    }

    /// startBackfillTask must not clobber an in-flight run's Task reference
    /// — otherwise a stray second call would leave cancelBackfill() unable
    /// to reach the run that's actually still going.
    func testStartBackfillTaskWhileRunningDoesNotReplaceTheInFlightTask() async {
        let blocking = FakeCLIRunner()
        blocking.blockUntilCancelled = true
        let (calls, call) = AsyncStream<Void>.makeStream()
        blocking.onRun = { _ in call.yield() }
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: blocking)

        vm.startBackfillTask(from: Date(timeIntervalSince1970: 0), to: Date())
        var started = calls.makeAsyncIterator()
        _ = await started.next() // the first run reached the CLI
        vm.startBackfillTask(from: Date(timeIntervalSince1970: 0), to: Date())
        XCTAssertEqual(blocking.invocations.count, 1, "the second call must not invoke the CLI again")

        vm.cancelBackfill()
        await untilObserved { !vm.isBackfilling }
        XCTAssertFalse(vm.isBackfilling, "cancelBackfill must still reach the original in-flight task")
    }

    /// SB7: startedAt moves from the sheet's own @State to the VM so the
    /// elapsed-timer display survives the sheet being dismissed and
    /// reopened — the same house async-op rule already applied to
    /// isBackfilling/backfillSummary above.
    func testBackfillStartedAtSetWhileRunningAndClearedOnTerminal() async {
        let blocking = FakeCLIRunner()
        blocking.blockUntilCancelled = true
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: blocking)
        XCTAssertNil(vm.backfillStartedAt)

        let task = Task { await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date()) }
        await untilObserved { vm.backfillStartedAt != nil }
        XCTAssertNotNil(vm.backfillStartedAt, "must be set while a run is in flight")

        task.cancel()
        await task.value
        XCTAssertNil(vm.backfillStartedAt, "cleared once the run reaches a terminal state")
    }

    /// House rule: async ops need VM-owned state so they survive the sheet
    /// being dismissed / the tab switched away from and back — nothing here
    /// holds onto the started Task, mirroring how the sheet's Start button
    /// fires an unstructured Task rather than a view-scoped `.task`.
    func testStartBackfillStateSurvivesNavigationAwayAndBack() async {
        let runner = FakeCLIRunner(stdout: Data(#"{"proposed":4,"cycles":3,"mentions_deduped":2}"#.utf8))
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)

        Task { await vm.startBackfill(from: Date(timeIntervalSince1970: 0), to: Date()) }

        await untilObserved { !vm.isBackfilling && vm.backfillSummary != nil }

        XCTAssertFalse(vm.isBackfilling)
        XCTAssertEqual(vm.backfillSummary, "Proposed 4 ideas (3 cycles, 2 duplicates skipped)")
        XCTAssertNil(vm.backfillError)
    }

    // MARK: - date formatting (SB1)

    /// SB1: the `--from`/`--to` formatter must render the UTC calendar day,
    /// not the machine's local day. 2026-01-01T23:30 UTC rolls to Jan 2nd
    /// local time in any zone east of UTC (this machine included), so an
    /// unpinned formatter would send the wrong date.
    func testStartBackfillFormatsDatesAsTheUTCCalendarDay() async throws {
        let runner = FakeCLIRunner(stdout: Data(#"{"proposed":0,"cycles":0,"mentions_deduped":0}"#.utf8))
        let vm = IdeasViewModel(dbManager: dbManager, cliRunner: runner)

        var comps = DateComponents()
        comps.timeZone = TimeZone(identifier: "UTC")
        comps.year = 2026
        comps.month = 1
        comps.day = 1
        comps.hour = 23
        comps.minute = 30
        let date = try XCTUnwrap(Calendar(identifier: .gregorian).date(from: comps))

        await vm.startBackfill(from: date, to: date)

        XCTAssertEqual(runner.invocations.first, ["ideas", "mine", "--from", "2026-01-01", "--to", "2026-01-01"])
    }

    // MARK: - parseBackfillEnvelope()

    /// SB9: `cycle=N` progress lines actually go to stderr and never reach
    /// this parser in practice — this pins the defensive last-line-parse
    /// behavior, not a real "ignores progress lines" requirement.
    func testParseBackfillEnvelopeDefensivelyTakesTheLastLine() {
        let stdout = Data("""
        cycle=1
        cycle=2
        cycle=3
        {"proposed":7,"cycles":3,"mentions_deduped":4}
        """.utf8)

        let envelope = IdeasViewModel.parseBackfillEnvelope(stdout)

        XCTAssertEqual(envelope?.proposed, 7)
        XCTAssertEqual(envelope?.cycles, 3)
        XCTAssertEqual(envelope?.mentionsDeduped, 4)
    }

    func testParseBackfillEnvelopeReturnsNilOnMalformedOutput() {
        XCTAssertNil(IdeasViewModel.parseBackfillEnvelope(Data("not json at all".utf8)))
    }
}
