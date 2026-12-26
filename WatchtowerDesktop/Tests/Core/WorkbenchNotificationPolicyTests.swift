import XCTest
@testable import WatchtowerCore

final class WorkbenchNotificationPolicyTests: XCTestCase {
    typealias Policy = WorkbenchNotificationPolicy

    private func snapshot(
        last: Int64 = 0,
        questions: [Policy.Question] = [],
        targets: [Int64: Policy.TargetState] = [:],
        asks: [Int64: Policy.OpenAsk] = [:],
        needs: [Int64: Policy.OwnerNeed] = [:],
        ownerTouched: Set<WorkbenchSubject> = []
    ) -> Policy.Snapshot {
        Policy.Snapshot(
            projectID: 1, projectName: "acme", lastAgentCommentID: last, questions: questions,
            targets: targets, ownerTouched: ownerTouched, openAsks: asks, needsOwner: needs
        )
    }

    private func question(_ id: Int64, target: Int64 = 10) -> Policy.Question {
        Policy.Question(id: id, targetID: target, targetTitle: "Task \(target)", body: "Which queue should retry?")
    }

    // MARK: persisted form (#604 S16)

    private let rawPairs: [(Policy.Snapshot, Policy.Snapshot)] = {
        func snap(
            last: Int64 = 0,
            questions: [Policy.Question] = [],
            targets: [Int64: Policy.TargetState] = [:],
            asks: [Int64: Policy.OpenAsk] = [:],
            lastActionID: Int64 = 0,
            actions: [Policy.PendingAction] = [],
            needs: [Int64: Policy.OwnerNeed] = [:]
        ) -> Policy.Snapshot {
            Policy.Snapshot(projectID: 1, projectName: "acme", lastAgentCommentID: last, questions: questions,
                            targets: targets, ownerTouched: [], openAsks: asks, lastActionID: lastActionID,
                            pendingActions: actions, needsOwner: needs)
        }
        let question = Policy.Question(id: 5, targetID: 10, targetTitle: "Ship the acme importer",
                                       body: "Which queue should retry?")
        return [
            (snap(last: 4), snap(last: 5, questions: [question])),
            (snap(targets: [1: .init(title: "Ship the acme importer", status: "in_progress"),
                            2: .init(title: "Rotate example.com keys", status: "todo")]),
             snap(targets: [1: .init(title: "Ship the acme importer", status: "done"),
                            2: .init(title: "Rotate example.com keys", status: "done")])),
            (snap(asks: [3: .init(title: "Pick a launch date", kind: .question)]),
             snap(asks: [3: .init(title: "Pick a launch date", kind: .question),
                         4: .init(title: "Review the acme diff", sessionID: 9, kind: .review)])),
            (snap(lastActionID: 2),
             snap(lastActionID: 3, actions: [.init(id: 3, tool: "send_slack_message", summary: "Post the acme recap")])),
            (snap(targets: [1: .init(title: "Ship the acme importer", status: "blocked")],
                  needs: [1: .init(since: "2026-12-25T10:00:00Z", question: "Which queue?")]),
             snap(targets: [1: .init(title: "Ship the acme importer", status: "blocked")],
                  needs: [1: .init(since: "2026-12-25T11:00:00Z", question: "Which queue?")]))
        ]
    }()

    func testPersistedSnapshotHoldsNoText() throws {
        for (previous, current) in rawPairs {
            for snapshot in [previous, current] {
                let json = try XCTUnwrap(String(data: try JSONEncoder().encode(snapshot.persisted), encoding: .utf8))
                for text in ["acme", "Ship the", "example.com", "Pick a launch", "Review the", "Which queue", "Post the"] {
                    XCTAssertFalse(json.contains(text), "\(text) in \(json)")
                }
            }
        }
        let persisted = try XCTUnwrap(rawPairs.first?.0.persisted)
        XCTAssertEqual(persisted.projectName, ContentDigest.of("acme"))
        XCTAssertTrue(persisted.projectName.hasPrefix("sha256:"))
    }

    func testDecideFromPersistedEqualsDecideFromRaw() throws {
        for (previous, current) in rawPairs {
            let raw = Policy.decide(previous: previous, current: current)
            XCTAssertFalse(raw.isEmpty, "each fixture announces something")
            XCTAssertEqual(Policy.decide(previous: previous.persisted, current: current), raw)
            // Through a save and a load, as the center does.
            let reloaded = try JSONDecoder().decode(Policy.Snapshot.self,
                                                    from: try JSONEncoder().encode(previous.persisted))
            XCTAssertEqual(Policy.decide(previous: reloaded, current: current), raw)
        }
    }

    // MARK: each kind

    func testAgentQuestionNotifiesWithABoardDeepLink() {
        let notices = Policy.decide(previous: snapshot(last: 4), current: snapshot(last: 5, questions: [question(5)]))
        XCTAssertEqual(notices.count, 1)
        XCTAssertEqual(notices[0].kind, .agentAsks)
        XCTAssertEqual(notices[0].title, "Agent asks on Task 10")
        XCTAssertEqual(notices[0].body, "acme: Which queue should retry?")
        XCTAssertEqual(notices[0].route, WorkbenchRoute(projectID: 1, pane: .board, subjectID: 10))
    }

    func testQuestionAtOrBelowTheWatermarkIsIgnored() {
        let notices = Policy.decide(previous: snapshot(last: 5), current: snapshot(last: 5, questions: [question(5), question(3)]))
        XCTAssertTrue(notices.isEmpty)
    }

    func testTargetMovedToDoneNotifiesAndOtherMovesDoNot() {
        let previous = snapshot(targets: [
            1: .init(title: "Task 1", status: "in_progress"),
            2: .init(title: "Task 2", status: "done"),
            3: .init(title: "Task 3", status: "todo")
        ])
        let current = snapshot(targets: [
            1: .init(title: "Task 1", status: "done"),
            2: .init(title: "Task 2", status: "done"),
            3: .init(title: "Task 3", status: "in_progress"),
            4: .init(title: "Task 4", status: "done")
        ])
        let notices = Policy.decide(previous: previous, current: current)
        XCTAssertEqual(notices.map(\.title), ["Task 1 done"])
        XCTAssertEqual(notices.first?.route, WorkbenchRoute(projectID: 1, pane: .board, subjectID: 1))
    }

    // MARK: owner writes

    func testOwnerWritesNeverNotify() {
        let previous = snapshot(targets: [7: .init(title: "Task 7", status: "todo")])
        let current = snapshot(targets: [7: .init(title: "Task 7", status: "done")], ownerTouched: [.target(7)])
        XCTAssertTrue(Policy.decide(previous: previous, current: current).isEmpty)
    }

    // MARK: coalescing

    func testThreeOrMoreOfOneKindCoalesceIntoOneSummary() {
        let current = snapshot(last: 9, questions: [question(7, target: 1), question(8, target: 2), question(9, target: 3)])
        let notices = Policy.decide(previous: snapshot(last: 6), current: current)
        XCTAssertEqual(notices.count, 1)
        XCTAssertEqual(notices[0].title, "3 agent questions")
        XCTAssertEqual(notices[0].body, "acme")
        XCTAssertEqual(notices[0].route, WorkbenchRoute(projectID: 1, pane: .board))
    }

    func testTwoOfAKindStayIndividualAndKindsCoalesceSeparately() {
        let previous = snapshot(targets: [1: .init(title: "A", status: "todo"), 2: .init(title: "B", status: "todo"),
                                          3: .init(title: "C", status: "todo")])
        let current = snapshot(
            last: 2,
            questions: [question(1), question(2)],
            targets: [1: .init(title: "A", status: "done"), 2: .init(title: "B", status: "done"),
                      3: .init(title: "C", status: "done")],
            asks: [1: ask("A1"), 2: ask("A2"), 3: ask("A3"), 4: ask("A4")]
        )
        let notices = Policy.decide(previous: previous, current: current)
        XCTAssertEqual(notices.map(\.kind), [.agentAsks, .agentAsks, .askOpened, .targetDone])
        XCTAssertEqual(notices[2].title, "Waiting for you (4)")
        XCTAssertEqual(notices[3].title, "3 targets done")
    }

    func testPersistedSnapshotDropsTransientParts() {
        let current = snapshot(last: 3, questions: [question(3)], asks: [4: ask("Review")], ownerTouched: [.target(1)])
        XCTAssertTrue(current.persisted.questions.isEmpty)
        XCTAssertTrue(current.persisted.ownerTouched.isEmpty)
        XCTAssertEqual(current.persisted.lastAgentCommentID, 3)
        XCTAssertEqual(Array(current.persisted.openAsks.keys), [4], "the open asks are what the next poll compares")
        XCTAssertEqual(current.persisted.openAsks[4]?.title, ContentDigest.of("Review"), "by id; the title is a digest")
    }

    // MARK: proposals from the project terminal (#166)

    private func proposals(_ last: Int64, _ pending: [Int64]) -> Policy.Snapshot {
        Policy.Snapshot(
            projectID: 1, projectName: "acme", lastAgentCommentID: 0, questions: [], targets: [:],
            ownerTouched: [], lastActionID: last,
            pendingActions: pending.map { .init(id: $0, tool: "send_slack_message", summary: "To: #ops in Acme — build is green") }
        )
    }

    func testANewPendingProposalAnnouncesItsApproval() {
        let notices = Policy.decide(previous: proposals(4, []), current: proposals(6, [3, 5]))
        XCTAssertEqual(notices.map(\.kind), [.actionAwaitsApproval], "only the proposal past the watermark")
        XCTAssertEqual(notices.first?.title, "Send to Slack awaits your approval")
        XCTAssertEqual(notices.first?.body, "acme: To: #ops in Acme — build is green")
        XCTAssertEqual(notices.first?.identifier, "project-1-actionAwaitsApproval-5")
    }

    func testAnUnknownWatermarkBaselinesSilently() {
        let previous = proposals(Policy.Snapshot.unknownActionWatermark, [])
        XCTAssertTrue(Policy.decide(previous: previous, current: proposals(9, [7, 8, 9])).isEmpty)
    }

    func testSnapshotPersistedBeforeProposalsDecodesWithAnUnknownWatermark() throws {
        let old = snapshot(last: 3)
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(old)) as? [String: Any])
        json.removeValue(forKey: "lastActionID")
        json.removeValue(forKey: "pendingActions")
        let decoded = try JSONDecoder().decode(Policy.Snapshot.self, from: JSONSerialization.data(withJSONObject: json))
        XCTAssertEqual(decoded.lastActionID, Policy.Snapshot.unknownActionWatermark)
        XCTAssertEqual(decoded.lastAgentCommentID, 3)
        let persisted = proposals(6, [5]).persisted
        XCTAssertTrue(persisted.pendingActions.isEmpty)
        XCTAssertEqual(try JSONDecoder().decode(Policy.Snapshot.self, from: JSONEncoder().encode(persisted)), persisted)
    }

    func testThreeProposalsInOnePollCoalesceOntoTheBoard() {
        let notices = Policy.decide(previous: proposals(0, []), current: proposals(3, [1, 2, 3]))
        XCTAssertEqual(notices.count, 1)
        XCTAssertEqual(notices.first?.title, "3 proposals await your approval")
        XCTAssertEqual(notices.first?.kind, .actionAwaitsApproval)
        XCTAssertEqual(notices.first?.route.pane, .board)
    }

    // MARK: a task that needs the owner (#1397)

    private func needing(_ needs: [Int64: Policy.OwnerNeed]) -> Policy.Snapshot {
        snapshot(targets: needs.keys.reduce(into: [:]) { $0[$1] = .init(title: "Task \($1)", status: "blocked") }, needs: needs)
    }

    func testATaskThatNeedsTheOwnerNotifies() throws {
        let need = Policy.OwnerNeed(since: "2026-12-25T10:00:00Z", question: "Delete trial-export?")
        let notices = Policy.decide(previous: snapshot(), current: needing([7: need]))
        XCTAssertEqual(notices.map(\.kind), [.taskNeedsYou])
        let notice = try XCTUnwrap(notices.first)
        XCTAssertEqual("\(notice.title) \(notice.body)", "Task 7 needs you: Delete trial-export?")
        XCTAssertEqual(notice.route, WorkbenchRoute(projectID: 1, pane: .task, subjectID: 7))
        XCTAssertTrue(Policy.decide(previous: needing([7: need]), current: needing([7: need])).isEmpty)

        let again = Policy.OwnerNeed(since: "2026-12-25T11:00:00Z", question: "Delete trial-export?")
        let second = try XCTUnwrap(Policy.decide(previous: needing([7: need]), current: needing([7: again])).first)
        XCTAssertNotEqual(second.identifier, notice.identifier, "the phone drops a repeated key")
    }

    /// The daemon stamps every block it finds after the update: none of those is news.
    func testABlockFromBeforeTheUpdateIsSeenWithoutANotice() {
        let old = Policy.OwnerNeed(since: "2026-12-25T10:00:00Z", question: "The agent did not say what it needs.", isOld: true)
        XCTAssertTrue(Policy.decide(previous: snapshot(), current: needing([1: old, 2: old, 3: old])).isEmpty)
        let new = Policy.OwnerNeed(since: "2026-12-25T11:00:00Z", question: "Sign in.")
        XCTAssertEqual(Policy.decide(previous: needing([1: old]), current: needing([1: new])).count, 1)
    }

    func testThreeTasksThatNeedTheOwnerCoalesce() {
        let need = Policy.OwnerNeed(since: "2026-12-25T10:00:00Z", question: "Sign in.")
        XCTAssertEqual(Policy.decide(previous: snapshot(), current: needing([1: need, 2: need])).count, 2)
        let three = Policy.decide(previous: snapshot(), current: needing([1: need, 2: need, 3: need]))
        XCTAssertEqual(three.map(\.title), ["3 tasks need you"])
        XCTAssertEqual(three.first?.route, WorkbenchRoute(projectID: 1, pane: .board))
    }

    /// The agent's text can neither hide characters nor turn the notice around, and is cut as an agent's question is.
    func testTheQuestionShowsItsHiddenCharactersAndIsCut() {
        let need = Policy.OwnerNeed(since: "2026-12-25T10:00:00Z", question: "Delete a\u{202E}b? " + String(repeating: "x", count: 300))
        let current = snapshot(targets: [1: .init(title: "Trial\u{200B} run", status: "blocked")], needs: [1: need])
        let notice = Policy.decide(previous: snapshot(), current: current).first
        XCTAssertEqual(notice?.title, #"Trial\u{200B} run needs you:"#)
        XCTAssertEqual(notice?.body.hasPrefix(#"Delete a\u{202E}b? xxx"#), true)
        XCTAssertEqual(notice?.body.count, 200)
    }

    /// A long name does not push the sentence out of the banner.
    func testALongTaskNameIsCutBeforeTheWords() {
        let current = snapshot(targets: [1: .init(title: String(repeating: "Export ", count: 28), status: "blocked")],
                               needs: [1: .init(since: "2026-12-25T10:00:00Z", question: "Sign in.")])
        let title = Policy.decide(previous: snapshot(), current: current).first?.title
        XCTAssertEqual(title?.count, 60 + "… needs you:".count)
        XCTAssertEqual(title?.hasSuffix("… needs you:"), true)
    }

    /// A snapshot saved before this kind existed: a new block that already waits is still told.
    func testASnapshotFromBeforeTheKindDecodes() throws {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(snapshot(last: 3))) as? [String: Any])
        json.removeValue(forKey: "needsOwner")
        let old = try JSONDecoder().decode(Policy.Snapshot.self, from: JSONSerialization.data(withJSONObject: json))
        XCTAssertEqual(Policy.decide(previous: old, current: needing([1: .init(since: "2026-12-25T10:00:00Z", question: "Sign in.")])).count, 1)
    }

    // MARK: owner asks (spec 2026-10-03 Part 8)

    private func ask(_ title: String, session: Int64? = 5, kind: OwnerAskKind? = nil) -> Policy.OpenAsk {
        Policy.OpenAsk(title: title, sessionID: session, kind: kind)
    }

    func testANewOpenAskAnnouncesItAndOpensItsSession() {
        let notices = Policy.decide(previous: snapshot(asks: [3: ask("Old")]),
                                    current: snapshot(asks: [3: ask("Old"), 4: ask("Review the plan")]))
        XCTAssertEqual(notices.map(\.kind), [.askOpened], "only the ask the previous poll did not see")
        XCTAssertEqual(notices.first?.title, "Agent asks: Review the plan")
        XCTAssertEqual(notices.first?.body, "acme")
        XCTAssertEqual(notices.first?.route, WorkbenchRoute(projectID: 1, pane: .terminal, subjectID: 5, askID: 4))
        XCTAssertEqual(notices.first?.identifier, "project-1-askOpened-4")
        XCTAssertTrue(Policy.decide(previous: snapshot(asks: [4: ask("Review the plan")]),
                                    current: snapshot(asks: [4: ask("Review the plan")])).isEmpty,
                      "still open: nothing new")
    }

    func testAnAskFiledOutsideTheAppOpensTheBoard() {
        let notices = Policy.decide(previous: snapshot(), current: snapshot(asks: [4: ask("Check it", session: nil)]))
        XCTAssertEqual(notices.first?.route, WorkbenchRoute(projectID: 1, pane: .board, askID: 4))
    }

    func testTwoAsksStayIndividualAndThreeCoalesce() {
        let two = Policy.decide(previous: snapshot(), current: snapshot(asks: [1: ask("A"), 2: ask("B")]))
        XCTAssertEqual(two.map(\.title), ["Agent asks: A", "Agent asks: B"])

        let three = Policy.decide(previous: snapshot(), current: snapshot(asks: [1: ask("A"), 2: ask("B"), 3: ask("C")]))
        XCTAssertEqual(three.count, 1)
        XCTAssertEqual(three.first?.kind, .askOpened)
        XCTAssertEqual(three.first?.title, "Waiting for you (3)")
        XCTAssertEqual(three.first?.route, WorkbenchRoute(projectID: 1, pane: .board))
    }

    /// The owner's answer only closes an ask: nothing is announced back.
    func testTheOwnersAnswerIsNotAnnounced() {
        let previous = snapshot(asks: [4: ask("Review the plan"), 5: ask("Check the build")])
        XCTAssertTrue(Policy.decide(previous: previous, current: snapshot(asks: [5: ask("Check the build")])).isEmpty)
        XCTAssertTrue(Policy.decide(previous: previous, current: snapshot()).isEmpty)
    }

    /// A snapshot persisted before asks existed decodes with no open asks it
    /// knows of, so its first poll announces none of the asks already open;
    /// the poll after that announces as usual.
    func testASnapshotPersistedBeforeAsksAnnouncesNothingOnItsFirstPoll() throws {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(snapshot(last: 3))) as? [String: Any])
        json.removeValue(forKey: "openAsks")
        json["documents"] = [1, ["title": "Spec", "updatedAt": "t1", "openOwnerComments": 0]]
        let old = try JSONDecoder().decode(Policy.Snapshot.self, from: JSONSerialization.data(withJSONObject: json))
        XCTAssertTrue(old.openAsks.isEmpty)
        XCTAssertFalse(old.asksKnown)
        XCTAssertEqual(old.lastAgentCommentID, 3, "the rest still reads; the retired documents key is ignored")

        let current = snapshot(asks: [1: ask("A"), 2: ask("B")])
        XCTAssertTrue(Policy.decide(previous: old, current: current).isEmpty)

        let saved = try JSONDecoder().decode(Policy.Snapshot.self, from: JSONEncoder().encode(current.persisted))
        XCTAssertTrue(saved.asksKnown)
        XCTAssertEqual(Policy.decide(previous: saved, current: snapshot(asks: [1: ask("A"), 2: ask("B"), 9: ask("New")]))
            .map(\.title), ["Agent asks: New"])
    }

    // MARK: ask kinds (#534)

    func testCheckAskNoticeSaysReadyToCheck() {
        let titles: [OwnerAskKind?: String] = [
            .check: "Ready to check: T", .review: "Ready for review: T",
            .question: "Agent asks: T", nil: "Agent asks: T"
        ]
        for (kind, title) in titles {
            let notices = Policy.decide(previous: snapshot(), current: snapshot(asks: [4: ask("T", kind: kind)]))
            XCTAssertEqual(notices.map(\.title), [title], "kind \(kind?.rawValue ?? "nil")")
            XCTAssertEqual(notices.first?.kind, .askOpened)
        }
    }

    func testCoalescedChecksSayReadyToCheck() {
        let checks = Policy.decide(previous: snapshot(), current: snapshot(asks: [
            1: ask("A", kind: .check), 2: ask("B", kind: .check), 3: ask("C", kind: .check)
        ]))
        XCTAssertEqual(checks.map(\.title), ["Ready to check (3)"])

        let reviews = Policy.decide(previous: snapshot(), current: snapshot(asks: [
            1: ask("A", kind: .review), 2: ask("B", kind: .review), 3: ask("C", kind: .review)
        ]))
        XCTAssertEqual(reviews.map(\.title), ["Ready for review (3)"])

        let checksAndReviews = Policy.decide(previous: snapshot(), current: snapshot(asks: [
            1: ask("A", kind: .check), 2: ask("B", kind: .review), 3: ask("C", kind: .check)
        ]))
        XCTAssertEqual(checksAndReviews.map(\.title), ["Ready to check (3)"])

        let mixed = Policy.decide(previous: snapshot(), current: snapshot(asks: [
            1: ask("A", kind: .check), 2: ask("B", kind: .check), 3: ask("C", kind: .question)
        ]))
        XCTAssertEqual(mixed.map(\.title), ["Waiting for you (3)"])
    }

    /// A snapshot persisted before the ask kind was read decodes, and the
    /// asks it already knew are not announced again once the kind shows.
    func testSnapshotWithoutAskKindDecodes() throws {
        let json = """
        {"projectID": 1, "projectName": "acme", "lastAgentCommentID": 0, "lastActionID": 0,
         "questions": [], "targets": [], "ownerTouched": [],
         "openAsks": [4, {"title": "T", "sessionID": 5}]}
        """
        let old = try JSONDecoder().decode(Policy.Snapshot.self, from: Data(json.utf8))
        XCTAssertTrue(old.asksKnown)
        XCTAssertEqual(old.openAsks, [4: ask("T")])
        XCTAssertNil(old.openAsks[4]?.kind)

        let current = snapshot(asks: [4: ask("T", kind: .check)])
        XCTAssertTrue(Policy.decide(previous: old, current: current).isEmpty, "a known ask is not re-announced")

        let saved = try JSONDecoder().decode(Policy.Snapshot.self, from: JSONEncoder().encode(current.persisted))
        XCTAssertEqual(saved.openAsks[4]?.kind, .check, "the kind round-trips")
    }

    /// A kind this build does not know decodes as nil (a question's notice)
    /// instead of failing the whole snapshot.
    func testSnapshotWithUnknownAskKindDecodesAsNil() throws {
        let json = """
        {"projectID": 1, "projectName": "acme", "lastAgentCommentID": 0, "lastActionID": 0,
         "questions": [], "targets": [], "ownerTouched": [],
         "openAsks": [4, {"title": "T", "sessionID": 5, "kind": "approval"}]}
        """
        let old = try JSONDecoder().decode(Policy.Snapshot.self, from: Data(json.utf8))
        XCTAssertEqual(old.openAsks, [4: ask("T")])
        XCTAssertNil(old.openAsks[4]?.kind)
        XCTAssertEqual(old.openAsks[4]?.noticeTitle, "Agent asks: T")
    }
}
