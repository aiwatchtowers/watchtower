import SwiftUI
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// One SESSIONS row (spec §4.5, §13 B2): the Mac's resolved dot, label and
/// glyph drawn as given, the report line, the open-ask pill and "N closed".
final class SessionRowTests: XCTestCase {
    private func session(_ overrides: [String: Any]) throws -> TerminalSessionState {
        try mirror(TerminalSessionState.self, DemoSeed.JSON.session(31, workbench: 7, overrides))
    }

    /// The Kit fixture's report fields (`terminal_session.json`).
    func testTheReportLineRendersTheFixtureValues() throws {
        let row = SessionRowModel(try session([
            "report_target_id": 415, "report_done": 1, "report_total": 2, "report_pr_line": "PR #175 open"
        ]), now: Date())
        XCTAssertEqual(row.metaItems.dropFirst().map(\.text), ["#415 · 1/2", "PR #175 open"])
    }

    /// Board #1008: the merged share reads as on the Mac's row, "3/32 · 25
    /// merged"; a share the Mac could not check says so; a payload from an
    /// older Mac (no merged keys) keeps the plain count.
    func testTheReportLineCarriesTheMergedShareLikeTheMac() throws {
        let merged = SessionRowModel(try session([
            "report_target_id": 415, "report_done": 3, "report_total": 32, "report_merged": 25,
            "report_pr_line": "PR #175 open"
        ]), now: Date())
        XCTAssertEqual(merged.metaItems.dropFirst().map(\.text), ["#415 · 3/32 · 25 merged", "PR #175 open"])

        let unchecked = SessionRowModel(try session([
            "report_target_id": 415, "report_done": 3, "report_total": 32, "report_merged": 25, "report_merged_stale": true
        ]), now: Date())
        XCTAssertEqual(unchecked.metaItems.dropFirst().map(\.text), ["#415 · 3/32 · 25 merged (unchecked)"])

        let olderMac = SessionRowModel(try session(["report_target_id": 415, "report_done": 3, "report_total": 32]), now: Date())
        XCTAssertEqual(olderMac.metaItems.dropFirst().map(\.text), ["#415 · 3/32"])
    }

    /// Spec 2026-11-18 §6.14: a session on a bench of several folders names
    /// its folder right after the caption; a one-folder bench (no key) looks
    /// as before.
    func testRowShowsFolderLabel() throws {
        let row = SessionRowModel(try session(["folder": "hub", "report_target_id": 415]), now: Date())
        XCTAssertEqual(row.folderLabel, "hub")
        XCTAssertEqual(row.metaItems.dropFirst().map(\.text), ["hub", "#415"])
        XCTAssertEqual(row.panelMetaItems.dropFirst().map(\.text), ["hub", "#415"])
        XCTAssertEqual(row.metaItems[1].tone, .secondary)

        let plain = SessionRowModel(try session([:]), now: Date())
        XCTAssertNil(plain.folderLabel)
        XCTAssertEqual(plain.metaItems.map(\.text), [plain.caption])
    }

    /// A sub-session shows flat, naming the session that started it.
    func testSubSessionShowsFromParent() throws {
        let row = SessionRowModel(try session(["folder": "site", "parent_session_id": 30]), now: Date())
        XCTAssertEqual(row.fromParent, "from #30")
        XCTAssertEqual(row.parentID, 30)
        XCTAssertEqual(row.metaItems.dropFirst().map(\.text), ["site", "from #30"])

        let top = SessionRowModel(try session([:]), now: Date())
        XCTAssertNil(top.fromParent)
        XCTAssertNil(top.parentID)
    }

    func testARecordWithoutAReportTargetHasNoReportLine() throws {
        let row = SessionRowModel(try session(["report_done": 1, "report_total": 2, "report_pr_line": "PR #175 open"]), now: Date())
        XCTAssertEqual(row.metaItems.map(\.text), [row.caption], "the caption alone")
    }

    func testAReportWithoutAPRLineOrTotalsStaysShort() throws {
        let noPR = SessionRowModel(try session(["report_target_id": 415, "report_done": 0, "report_total": 3]), now: Date())
        XCTAssertEqual(noPR.metaItems.dropFirst().map(\.text), ["#415 · 0/3"])
        let noTotals = SessionRowModel(try session(["report_target_id": 415, "report_pr_line": ""]), now: Date())
        XCTAssertEqual(noTotals.metaItems.dropFirst().map(\.text), ["#415"])
    }

    /// Every published tone maps to exactly the system colour of spec §14;
    /// a tone from a newer Mac falls back to secondary.
    func testEveryStateToneMapsToItsSystemColour() {
        let expected: [TerminalSessionState.Tone: Color] = [
            .green: .green, .orange: .orange, .blue: .blue, .red: .red, .secondary: .secondary, .purple: .purple
        ]
        XCTAssertEqual(Set(expected.keys), Set(TerminalSessionState.Tone.knownValues))
        for (tone, color) in expected {
            XCTAssertEqual(PhoneTone(tone).color, color, "tone \(tone.rawValue)")
        }
        XCTAssertEqual(PhoneTone(TerminalSessionState.Tone(rawValue: "teal")), .secondary)
    }

    func testANonLiveSessionDrawsARingAndALiveOneAFill() throws {
        let stopped = SessionRowModel(try session([
            "live": false, "is_ring": true, "state_kind": "stopped", "state_caption": "Stopped", "state_tone": "secondary"
        ]), now: Date())
        XCTAssertTrue(stopped.isRing)
        let working = SessionRowModel(try session(["state_kind": "working", "state_caption": "Working"]), now: Date())
        XCTAssertFalse(working.isRing)
    }

    func testTheLabelIsTheMacCaptionAndANonLiveRowAddsItsAge() throws {
        let now = Date()
        let waiting = SessionRowModel(try session([
            "state_kind": "waiting_on_ask", "state_caption": "Waiting for you · ask #109", "state_tone": "orange",
            "state_glyph": "questionmark", "open_asks": 1
        ]), now: now)
        XCTAssertEqual(waiting.caption, "Waiting for you · ask #109")
        XCTAssertEqual(waiting.tone, .orange)
        XCTAssertEqual(waiting.glyph, "questionmark")

        let stopped = SessionRowModel(try session([
            "live": false, "is_ring": true, "state_kind": "stopped", "state_caption": "Stopped", "state_tone": "secondary",
            "last_active_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-3 * 3_600 - 60))
        ]), now: now)
        XCTAssertEqual(stopped.caption, "Stopped · 3h")
        XCTAssertNil(stopped.glyph, "an empty glyph draws none")
    }

    /// Board #516: a live session says how long it has been in its state, so
    /// a session stuck at a prompt reads as stuck; no stamp, no age.
    func testALiveRowAddsTheTimeInItsState() throws {
        let now = Date()
        let approval = SessionRowModel(try session([
            "state_kind": "needs_approval", "state_caption": "Needs approval", "state_tone": "orange",
            "state_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-40 * 60 - 5)),
            "last_active_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-3 * 3_600))
        ]), now: now)
        XCTAssertEqual(approval.caption, "Needs approval · 40m", "the state's age, not the last activity")
        XCTAssertEqual(approval.metaItems.first?.text, approval.caption)

        let unknown = SessionRowModel(try session(["state_kind": "running", "state_caption": "Running"]), now: now)
        XCTAssertEqual(unknown.caption, "Running")
    }

    func testOpenAndClosedAskCounts() throws {
        let row = SessionRowModel(try session(["open_asks": 2, "closed_asks": 3]), now: Date())
        XCTAssertEqual(row.openAsks, 2)
        XCTAssertEqual(row.metaItems.last?.text, "3 closed")
        let none = SessionRowModel(try session([:]), now: Date())
        XCTAssertFalse(none.metaItems.contains { $0.text.hasSuffix("closed") })
    }

    /// Review focus 2 (design pass S3, §9.4): the caption in the session's
    /// tone first, then the report, the PR line and "N closed" last, so it
    /// is the first to truncate; no mini progress bar.
    func testTheMetaLineIsCaptionThenReportThenPRThenClosed() throws {
        let row = SessionRowModel(try session([
            "state_kind": "waiting_on_ask", "state_caption": "Waiting for you · ask #109 · 2 asks", "state_tone": "orange",
            "open_asks": 2, "closed_asks": 2, "report_target_id": 415, "report_done": 1, "report_total": 2,
            "report_pr_line": "PR #175 open"
        ]), now: Date())
        XCTAssertEqual(row.metaItems.map(\.text), ["Waiting for you · ask #109 · 2 asks", "#415 · 1/2", "PR #175 open", "2 closed"])
        XCTAssertEqual(row.metaItems.first?.tone, .orange)
        XCTAssertEqual(row.metaItems.first?.role, .session(isWaiting: true))
        XCTAssertTrue(row.metaItems.dropFirst().allSatisfy { $0.tone == .secondary })
        XCTAssertFalse(row.toneUses.contains { $0.role == .progress }, "the mini progress bar is gone")
    }

    /// U6 (spec 2026-11-05 §3.5): a working session the Mac cannot watch
    /// shows the Mac's "Working · not watched" caption and names the reason
    /// in its hint, the Mac's `watch_help` as given; a record without it
    /// (watched) has none.
    func testANotWatchedSessionShowsTheMacCaptionAndItsReason() throws {
        let help = "This session's log is compressed, so Watchtower can't read it. Watching starts again with the next prompt."
        let row = SessionRowModel(try session([
            "state_kind": "working", "state_caption": "Working · not watched", "state_tone": "green",
            "watch_issue": "compressed", "watch_help": help
        ]), now: Date())
        XCTAssertTrue(row.caption.hasPrefix("Working · not watched"))
        XCTAssertEqual(row.watchHint, help)
        let watched = SessionRowModel(try session(["state_kind": "working", "state_caption": "Working"]), now: Date())
        XCTAssertNil(watched.watchHint)
    }

    /// #4097: a start still in flight reads "Starting" in the row, with no age, however long it takes (the card says
    /// the rest); the dot stays as the tower sent it.
    func testAStartInFlightReadsStartingNotNotRunning() throws {
        let starting = try session([
            "state_kind": "not_started", "state_caption": "Not running", "state_tone": "secondary", "live": false,
            "is_ring": true, "starting": true
        ])
        for now in [starting.createdAt, starting.createdAt.addingTimeInterval(3_600)] {
            let row = SessionRowModel(starting, now: now)
            XCTAssertEqual(row.caption, "Starting")
            XCTAssertEqual(row.metaItems.first?.text, "Starting")
            XCTAssertEqual(row.panelMetaItems.first?.text, "Starting")
            XCTAssertNil(row.time, "no age beside it")
            XCTAssertEqual(row.tone, PhoneTone(starting.stateTone))
            XCTAssertTrue(row.isRing)
        }
    }

    func testOnlyAStartInFlightReadsStarting() throws {
        let stamp = DemoSeed.JSON.stamp(Date())
        let others: [[String: Any]] = [
            ["state_kind": "not_started", "live": false, "starting": false],
            ["state_kind": "not_started", "live": true, "starting": true],
            ["state_kind": "failed", "live": false, "starting": true]
        ]
        for overrides in others {
            let record = try session(overrides.merging(["state_caption": "Not running", "last_active_at": stamp]) { old, _ in old })
            let row = SessionRowModel(record, now: record.lastActiveAt)
            XCTAssertTrue(row.caption.hasPrefix("Not running"), "\(overrides)")
            XCTAssertEqual(row.panelMetaItems.first?.text, "Not running", "\(overrides)")
        }
    }
}
