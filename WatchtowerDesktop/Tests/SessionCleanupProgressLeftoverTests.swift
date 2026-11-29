import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// A sweep apply of two ticked leftovers, fed line by line from Go's own
/// stream (`internal/sessioncleanup/testdata/leftover_apply.jsonl`, written
/// by cmd's `TestCleanupCmd_LeftoverApplyStreamGolden`): one is removed,
/// the other was replaced after the owner's plan and the re-check keeps it.
/// The screen's rows after it (spec 2026-11-28 §1 "Result rows").
final class SessionCleanupProgressLeftoverTests: XCTestCase {
    private static let fixture = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop
        .deletingLastPathComponent() // repository root
        .appendingPathComponent("internal/sessioncleanup/testdata/leftover_apply.jsonl")

    private let now = ISO8601DateFormatter().date(from: "2026-11-28T12:00:00Z") ?? Date()

    private func events() throws -> [SessionCleanupEvent] {
        let lines = try String(contentsOf: Self.fixture, encoding: .utf8).split(separator: "\n").map(String.init)
        let events = lines.compactMap(SessionCleanupEvent.decode(line:))
        XCTAssertEqual(events.count, lines.count, "a line of leftover_apply.jsonl did not decode")
        return events
    }

    func testRemovedLeftoverLeavesAndTheRecheckedOneKeepsItsTag() throws {
        let events = try events()
        guard case let .done(result)? = events.last else { return XCTFail("no done line") }
        // The apply's re-plan sees the replaced folder under its new inode;
        // the key the owner ticked (the old inode) is the one the re-check
        // kept. The owner's plan is the stream's checked and sized lines
        // with that key in place of the new one.
        let ticked = try XCTUnwrap(result.items.first { $0.reason == .known(.checkFailed) }).key
        let removed = try XCTUnwrap(result.items.first(where: \.done)).key
        var progress = SessionCleanupProgress(runID: 1)
        for event in events {
            switch event {
            case .listed, .checked, .sized: progress.absorbPlan(event, now: now)
            default: break
            }
        }
        let replanned = try XCTUnwrap(progress.items.firstIndex { $0.name == "replaced" })
        progress.items[replanned].key = ticked
        let applied: Set<String> = [ticked, removed]

        for event in events { progress.absorbApply(event, applied: applied) }

        XCTAssertEqual(progress.items.map(\.key), [ticked], "removed row left, re-plan rows never added")
        XCTAssertTrue(progress.removing.isEmpty)
        let model = CleanupScreenModel(items: progress.items, checking: progress.checking, sizing: progress.sizing,
                                       removing: progress.removing, now: now)
        let row = try XCTUnwrap(model.leftoverRows(filters: CleanupFilters(), sort: .size, ascending: false).first)
        XCTAssertEqual(row.title, "replaced")
        XCTAssertEqual(row.subtitle, "folder")
        XCTAssertEqual(row.sizeText, "~4.1 KB")
        XCTAssertEqual(row.lastCommitText, "Changed 2 days ago")
        XCTAssertEqual(row.state, .changedSinceCheck("Changed since the check"))
        XCTAssertFalse(row.canChoose)
        let text = CleanupScreenModel.resultText(result, sent: applied)
        XCTAssertEqual(text.freed, "Freed ~4.1 KB · removed 1 folder")
        XCTAssertEqual(text.kept, "kept 1 — changed since the check")
    }

    func testRemovingMarksTheTickedLeftover() throws {
        let events = try events()
        var progress = SessionCleanupProgress(runID: 1)
        for event in events {
            if case .removing = event { progress.absorbApply(event, applied: []) }
        }
        XCTAssertEqual(progress.removing.count, 1)
        XCTAssertTrue(progress.removing.allSatisfy { $0.hasPrefix("leftover:") })
    }

    /// The ended run's notes reach the screen; a new listing clears them.
    func testTheDonePlansNotesAreKept() throws {
        let url = Self.fixture.deletingLastPathComponent().appendingPathComponent("leftover_plan.json")
        var plan = try JSONDecoder().decode(SessionCleanupPlan.self, from: Data(contentsOf: url))
        plan.notes = ["Couldn't read .claude/worktrees: permission denied"]
        var progress = SessionCleanupProgress(runID: 1)
        progress.absorbPlan(.done(plan), now: now)
        XCTAssertEqual(progress.notes, plan.notes)
        progress.absorbPlan(.listed([]), now: now)
        XCTAssertEqual(progress.notes, [])
        progress.absorbApply(.done(plan), applied: [])
        XCTAssertEqual(progress.notes, plan.notes)
    }

    func testASettledLeftoverIsMarked() throws {
        let events = try events()
        guard case let .done(result)? = events.last else { return XCTFail("no done line") }
        let ticked = try XCTUnwrap(result.items.first { $0.reason == .known(.checkFailed) })
        var plan = ticked
        plan.detail = "dir"
        var progress = SessionCleanupProgress(runID: 1)
        progress.items = [plan]
        progress.absorbApply(.done(result), applied: [ticked.key])
        XCTAssertEqual(progress.items.first?.settledByApply, true)
        XCTAssertEqual(progress.items.first?.detail, "dir")
    }
}
