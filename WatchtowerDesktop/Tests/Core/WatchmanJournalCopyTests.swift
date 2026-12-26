import XCTest
@testable import WatchtowerCore

/// Pins the journal's copy (spec §10 and the phase-2 plan's verbatim lines).
final class WatchmanJournalCopyTests: XCTestCase {
    typealias Copy = WatchmanJournalCopy

    private let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    private func date(_ text: String) -> Date { AutomationDates.parse(text) ?? .distantPast }

    /// The busy line while questions wait for learning (tuning spec §3).
    func testWaitingForLearningLines() {
        XCTAssertEqual(Copy.waitingForLearning(percent: 42, count: 3), "Waiting for learning (42%): 3 questions")
        XCTAssertEqual(Copy.waitingForLearning(percent: 7, count: 1), "Waiting for learning (7%): 1 question")
        XCTAssertEqual(Copy.waitingForLearningPaused, "Waiting for learning — background AI is paused")
        XCTAssertEqual(Copy.waitingForLearning(percent: nil, count: 3), "Waiting for learning: 3 questions",
                       "no percent known yet")
        XCTAssertEqual(Copy.waitingForLearning(percent: nil, count: 1), "Waiting for learning: 1 question")
    }

    /// The stall card (tuning spec §4b): the session's title, the reason Go
    /// stored (either one), "<workbench> · <HH:MM> · stopped".
    func testStallCardLines() {
        let created = date("2026-11-17T02:14:00Z")
        let pings = WatchmanItem(id: 1, workbenchName: "acme-api", sessionID: 41,
                                 sessionTitle: "Ship task 3 of the billing plan", kind: "stall", outcome: "parked",
                                 parkReason: "The agent stopped and did not go on after 3 pings", createdAt: created)
        XCTAssertEqual(Copy.stallTitle(pings), "#41 Ship task 3 of the billing plan")
        XCTAssertEqual(Copy.stallReason(pings), "The agent stopped and did not go on after 3 pings")
        XCTAssertEqual(Copy.stallMeta(pings, calendar: calendar), "acme-api · 02:14 · stopped")
        let stuck = WatchmanItem(id: 2, sessionID: 42, kind: "stall", outcome: "parked",
                                 parkReason: "The agent stopped and Watchman could not get a ping through for 9 minutes",
                                 createdAt: created)
        XCTAssertEqual(Copy.stallTitle(stuck), "Session 42", "a session with no title: by its id")
        XCTAssertEqual(Copy.stallReason(stuck),
                       "The agent stopped and Watchman could not get a ping through for 9 minutes")
        XCTAssertEqual(Copy.stallMeta(stuck, calendar: calendar), "02:14 · stopped")
        XCTAssertEqual(Copy.stallReason(WatchmanItem(id: 3, kind: "stall", outcome: "parked", createdAt: created)),
                       "The agent stopped")
    }

    /// Home's line (Home switches spec §5): singular or plural by count, the
    /// unsure part only above 0.
    func testHomeRowText() {
        func line(_ decided: Int, _ unsure: Int) -> String {
            Copy.homeRow(WatchmanNightCounts(start: date("2026-11-16T12:00:00Z"), decided: decided, unsure: unsure,
                                             waiting: 2))
        }
        XCTAssertEqual(line(0, 0), "Night: 0 decisions")
        XCTAssertEqual(line(1, 0), "Night: 1 decision")
        XCTAssertEqual(line(1, 1), "Night: 1 decision · 1 unsure")
        XCTAssertEqual(line(14, 0), "Night: 14 decisions")
        XCTAssertEqual(line(14, 2), "Night: 14 decisions · 2 unsure")
        let parts = Copy.homeRowParts(WatchmanNightCounts(start: date("2026-11-16T12:00:00Z"), decided: 4, unsure: 1,
                                                          waiting: 0))
        XCTAssertEqual(parts.decisions, "Night: 4 decisions")
        XCTAssertEqual(parts.unsure, "1 unsure")
        XCTAssertNil(parts.merges, "no merges part at 0")
    }

    /// Home's merges part (#3058): singular or plural, nil at 0.
    func testHomeRowMergesPart() {
        func merges(_ count: Int) -> String? {
            var counts = WatchmanNightCounts(start: date("2026-11-16T12:00:00Z"), decided: 4, unsure: 1, waiting: 0)
            counts.merges = count
            return Copy.homeRowParts(counts).merges
        }
        XCTAssertNil(merges(0))
        XCTAssertEqual(merges(1), "1 merge waits for you")
        XCTAssertEqual(merges(3), "3 merges wait for you")
    }

    func testGapLine() {
        let gap = date("2026-11-17T02:10:00Z")...date("2026-11-17T03:05:00Z")
        XCTAssertEqual(Copy.gapLine(gap, calendar: calendar), "the Mac slept from 02:10 to 03:05, nothing ran")
    }

    func testOwnerFirstAndSessionEndedLines() {
        let created = date("2026-11-17T02:00:00Z")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 1, outcome: "owner_first", createdAt: created)),
                       "the owner answered first")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 2, outcome: "answered", delivery: "no_session", createdAt: created)),
                       "session ended")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 3, outcome: "answered", createdAt: created)), "Answered in the session")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 4, outcome: "approved", createdAt: created)), "Approved the review round")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 5, outcome: "changes", createdAt: created)),
                       "Asked for changes in the review round")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 6, outcome: "superseded", createdAt: created)),
                       "The ask was withdrawn before the answer")
    }

    /// P25: a line the session's channel did not confirm is not "answered".
    func testUnknownDeliveryIsNotAnswered() {
        let created = date("2026-11-17T02:00:00Z")
        for outcome in ["answered", "approved", "changes"] {
            XCTAssertEqual(Copy.outcome(WatchmanItem(id: 1, outcome: outcome, delivery: "unknown", createdAt: created)),
                           "may not have reached the session", outcome)
        }
    }

    /// P18: a held line is answered, not yet in the session.
    func testHeldDeliveryIsNotAnswered() {
        let created = date("2026-11-17T02:00:00Z")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 1, outcome: "answered", delivery: "held", createdAt: created)),
                       "Answered, waiting to reach the session")
        for outcome in ["approved", "changes"] {
            XCTAssertEqual(Copy.outcome(WatchmanItem(id: 2, outcome: outcome, delivery: "held", createdAt: created)),
                           "Reviewed, waiting to reach the session", outcome)
        }
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 3, outcome: "answered", delivery: "submitted", createdAt: created)),
                       "Answered in the session", "a sent line keeps today's text")
    }

    /// A parked or handed item reads its reason whatever its delivery.
    func testParkedReviewKeepsItsReason() {
        let created = date("2026-11-17T02:00:00Z")
        for delivery in ["held", "unknown"] {
            XCTAssertEqual(Copy.outcome(WatchmanItem(id: 1, kind: "review_code", outcome: "parked",
                                                     parkReason: "needs the owner", delivery: delivery, createdAt: created)),
                           "Parked: needs the owner", delivery)
            XCTAssertEqual(Copy.outcome(WatchmanItem(id: 2, outcome: "handed",
                                                     rationale: "a design call", delivery: delivery, createdAt: created)),
                           "Handed to you: a design call", delivery)
        }
    }

    func testMergeRelevanceAndDriveCopy() {
        let created = date("2026-11-17T05:12:00Z")
        XCTAssertEqual(Copy.kindName("merge"), "Merge")
        XCTAssertEqual(Copy.kindName("relevance"), "Task check")
        XCTAssertEqual(Copy.kindName("drive"), "Target")
        XCTAssertEqual(Copy.question(WatchmanItem(id: 1, kind: "relevance", question: "", createdAt: created)), "Task check")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 2, kind: "merge", outcome: "merged", choice: "PR #12 into main",
                                                 createdAt: created)), "Merged PR #12 into main")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 3, kind: "merge", outcome: "deferred_to_end", createdAt: created)),
                       "Waits for the last task")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 4, kind: "relevance", outcome: "overridden", createdAt: created)),
                       "Reopened after Watchman closed it")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 6, kind: "relevance", outcome: "answered", choice: "done", createdAt: created)),
                       "Closed the task — marked done")
        XCTAssertEqual(Copy.outcome(WatchmanItem(id: 7, kind: "relevance", outcome: "answered", choice: "obsolete",
                                                 createdAt: created)), "Closed the task — obsolete")
        XCTAssertEqual(Copy.meta(WatchmanItem(id: 8, kind: "relevance", category: "relevance", createdAt: created)),
                       "Task check")
        XCTAssertEqual(Copy.meta(WatchmanItem(id: 5, kind: "merge", confidence: "high", category: "", createdAt: created)),
                       "confidence high · Merge")
        XCTAssertEqual([Copy.undo, Copy.undone], ["Undo", "You reopened this task — Watchman will not close it again"])
        XCTAssertEqual(Copy.undoNothing, "This task changed after Watchman closed it, so there is nothing to undo.")
    }

    func testEveryCardLabel() {
        XCTAssertEqual(Copy.title, "Watchman")
        XCTAssertEqual(Copy.waitingTitle, "WAITING FOR YOU")
        XCTAssertEqual(Copy.checksTitle, "Checks nobody ran")
        XCTAssertEqual(Copy.decidedTitle, "Decided")
        XCTAssertEqual([Copy.unsureBadge, Copy.choseLabel, Copy.leanedOn], ["Unsure", "Chose", "Leaned on"])
        XCTAssertEqual(Copy.checkLine, "Not run by you — Watchman continued")
        XCTAssertEqual(Copy.daemonStopped, "Watchman is not running — the daemon is stopped")
        XCTAssertEqual(Copy.retry, "Retry")
        XCTAssertTrue(Copy.readFailed.contains("nothing was lost"))
        XCTAssertTrue(Copy.emptyHint.contains("Use Watchman on a session strip"))
        XCTAssertEqual(Copy.deciding("Store the window per workbench?\nmore"), "Deciding: Store the window per workbench?")

        let created = date("2026-11-17T05:12:00Z")
        let parked = WatchmanItem(id: 1, workbenchName: "acme-api", sessionID: 4, outcome: "parked",
                                  parkReason: "the PR was closed", createdAt: created)
        XCTAssertEqual(Copy.waitingReason(parked), "Parked: the PR was closed")
        XCTAssertEqual(Copy.place(parked, calendar: calendar), "acme-api · session 4 · 05:12")
        let handed = WatchmanItem(id: 2, outcome: "handed", rationale: "issue a new token in the provider's console",
                                  createdAt: created)
        XCTAssertEqual(Copy.waitingReason(handed), "Handed to you: issue a new token in the provider's console")
        let decided = WatchmanItem(id: 3, kind: "permission", confidence: "low", category: "", createdAt: created)
        XCTAssertEqual(Copy.meta(decided), "confidence low · permission")
        XCTAssertEqual(Copy.meta(WatchmanItem(id: 4, confidence: "high", category: "design", createdAt: created)),
                       "confidence high · design")
        XCTAssertEqual(Copy.question(WatchmanItem(id: 5, kind: "review_code", question: "", createdAt: created)),
                       "Code review")
    }

    func testNightLinesAndHeader() {
        let start = date("2026-11-16T12:00:00Z")
        let now = date("2026-11-17T09:00:00Z")
        XCTAssertEqual(Copy.nightTitle(start, now: now, calendar: calendar), "Tonight")
        XCTAssertEqual(Copy.nightTitle(start, now: date("2026-11-17T13:00:00Z"), calendar: calendar), "Night of 16 Nov")

        let unsure = WatchmanItem(id: 1, createdAt: date("2026-11-17T01:40:00Z"),
                                  decidedAt: date("2026-11-17T01:41:00Z"))
        let sure = WatchmanItem(id: 2, unsure: false, createdAt: date("2026-11-17T07:00:00Z"),
                                decidedAt: date("2026-11-17T07:30:00Z"))
        let waiting = WatchmanItem(id: 3, outcome: "parked", createdAt: date("2026-11-17T03:00:00Z"))
        var night = WatchmanNight(date: start, waiting: [waiting], decided: [unsure, sure], costUSD: 3.4)
        XCTAssertEqual(Copy.nightListLine(night, live: false), "2 decided · 1 unsure · 1 waiting")
        XCTAssertEqual(Copy.nightListLine(night, live: true), "In progress · 2 decided so far")
        XCTAssertEqual(Copy.nightSpan(night, live: false, calendar: calendar), "01:40–07:30 · the Mac stayed awake")
        XCTAssertEqual(Copy.nightSpan(night, live: true, calendar: calendar), "Since 01:40 · Watchman is on")
        XCTAssertEqual(Copy.cost(night.costUSD, tonight: true), "Cost tonight $3.40")
        XCTAssertEqual(Copy.cost(night.costUSD, tonight: false), "Cost $3.40")
        XCTAssertEqual(Copy.decidedSummary(unsure: 2, sure: 12), "2 unsure · 12 sure")
        XCTAssertEqual(Copy.decidedSummary(unsure: 3, sure: 0), "3 unsure")

        night.gaps = [date("2026-11-17T02:10:00Z")...date("2026-11-17T03:00:00Z")]
        XCTAssertEqual(Copy.nightSpan(night, live: false, calendar: calendar), "01:40–07:30")
        night.decided = [sure]
        night.waiting = []
        XCTAssertEqual(Copy.nightListLine(night, live: false), "1 decided · all sure")
    }

    /// C1: the Watchman entry has its own empty-state copy key.
    func testEmptyStateCopyKey() throws {
        let copy = try XCTUnwrap(EmptyStateCopyTable.copy(for: Copy.emptyCopyKey, briefingHour: 8))
        XCTAssertEqual(copy.title, "No night yet")
        XCTAssertTrue(copy.landsHere.hasPrefix("When you hand a session to Watchman and leave"))
        XCTAssertNil(copy.primaryAction)
    }

    /// OK, Correct… and where a correction went (Task 17).
    func testFeedbackLines() {
        XCTAssertEqual([Copy.ok, Copy.correct, Copy.openSession, Copy.markDone],
                       ["OK", "Correct…", "Open session", "Mark done"])
        XCTAssertEqual(Copy.okGiven, "You marked this OK — Watchman learns from it")
        XCTAssertEqual(Copy.corrected("Global.\nOne window."), "You corrected: Global.")
        XCTAssertEqual(Copy.sending, "Sending your correction…")
        XCTAssertEqual(Copy.sentToSession(3), "Sent to session 3")
        XCTAssertEqual(Copy.typedIntoSession(3), "Typed into session 3 — press Return there to send it")
        XCTAssertEqual(Copy.copiedForSession(3), "On the clipboard — paste it into session 3")
        XCTAssertEqual(Copy.heldForSession(3), "Waiting to go into session 3 — it is on a permission prompt")
        XCTAssertEqual(Copy.startedSession(42), "Started session 42 with your correction")
        XCTAssertEqual(Copy.notSent("the workbench is gone"), "Not sent — the workbench is gone")
        XCTAssertEqual(Copy.saveFailed("database is locked"), "Couldn't save: database is locked")
        XCTAssertEqual([Copy.correctTitle, Copy.correctQuestion, Copy.cancel, Copy.sendCorrection],
                       ["Correct this decision", "What would you have decided?", "Cancel", "Send Correction"])
        let item = WatchmanItem(id: 9, workbenchName: "acme-api", sessionID: 0, targetID: 0, question: "Rename it?",
                                createdAt: date("2026-11-17T02:00:00Z"))
        XCTAssertEqual(Copy.correctionLine(item, text: " Keep it.\n\n Ship. "),
                       "Watchman decided \"Rename it?\" while I was away. My correction: Keep it. Ship.")
    }

    // MARK: - Stopped commands

    private func stopped(_ limit: String, _ question: String, outcome: String = "parked") -> WatchmanItem {
        WatchmanItem(id: 1, kind: "guard", outcome: outcome, question: question, parkReason: limit, createdAt: .distantPast)
    }

    /// No stored limit name reaches the owner (#1397).
    func testStoppedCommandHasNoLimitName() {
        let known = stopped("delete_outside", "delete_outside — Bash: rm -r /srv/old")
        XCTAssertEqual(Copy.question(known), "Bash: rm -r /srv/old")
        XCTAssertEqual(Copy.waitingReason(known), "Parked: a delete outside the project")
        let input = stopped("unreadable", "unreadable — Bash: \(Copy.unreadInput)")
        XCTAssertEqual(Copy.question(input), "Watchman could not read a command or your limits")
        XCTAssertEqual(Copy.waitingReason(input), "Parked: a command that could not be read")
        XCTAssertEqual(Copy.waitingReason(stopped("new_limit", "new_limit — Bash: x")), "Stopped by the guard")
        XCTAssertEqual(Copy.question(stopped("new_limit", "new_limit — Bash: x")), "Bash: x")
        let failing = stopped("Watchman cannot check commands", "Watchman cannot check commands: no model")
        XCTAssertEqual(Copy.question(failing), "Watchman cannot check commands: no model")
        XCTAssertEqual(Copy.waitingReason(failing), "Stopped by the guard", "the title says it already")
        // Only the guard's reasons are limits.
        XCTAssertEqual(Copy.waitingReason(WatchmanItem(id: 1, outcome: "parked", parkReason: "tag", createdAt: .distantPast)),
                       "Parked: tag")
    }

    /// The words are Go's (`limitWords`), and every limit Go can store has some.
    func testLimitWordsMatchGo() throws {
        let root = (0..<4).reduce(URL(fileURLWithPath: #filePath)) { url, _ in url.deletingLastPathComponent() }
        func source(_ path: String) throws -> String {
            try String(contentsOf: root.appendingPathComponent(path), encoding: .utf8)
        }
        let declarations = try source("internal/watchman/hardlimit.go") + source("internal/watchman/extralimit.go")
        var names: [String: String] = [:]
        for match in declarations.matches(of: #/(Limit[A-Za-z]+) +HardLimit = "([a-z_]+)"/#) {
            names[String(match.output.1)] = String(match.output.2)
        }
        XCTAssertEqual(Set(names.values), Set(Copy.limitWords.keys))

        let block = try source("internal/watchmanblock/block.go")
        let after = try XCTUnwrap(block.components(separatedBy: "func limitWords(").dropFirst().first)
        let body = try XCTUnwrap(after.components(separatedBy: "\n}\n").first)
        var words: [String: String] = [:]
        for arm in body.matches(of: #/case ([^:]+):\s+return "([^"]+)"/#) {
            for constant in arm.output.1.matches(of: #/Limit[A-Za-z]+/#) {
                words[try XCTUnwrap(names[String(constant.output)])] = String(arm.output.2)
            }
        }
        // Go has no words for the two Watchman checks himself.
        let own: Set = ["unreadable", "outside_folder"]
        XCTAssertEqual(words, Copy.limitWords.filter { !own.contains($0.key) })
        XCTAssertTrue(try source("cmd/workbench_watchman_guard.go").contains("\"\(Copy.unreadInput)\""))
    }
}
