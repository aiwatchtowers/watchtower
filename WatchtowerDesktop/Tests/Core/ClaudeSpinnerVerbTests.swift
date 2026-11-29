import XCTest
@testable import WatchtowerCore

final class ClaudeSpinnerVerbTests: XCTestCase {
    private let promptBox = [
        "╭──────────────────────────────────────────────╮",
        "│ > fix the build                              │",
        "╰──────────────────────────────────────────────╯",
        "  ? for shortcuts                ⏵⏵ accept edits on"
    ]

    func testEveryGlyphAndStatusShape() {
        let samples: [(String, String)] = [
            ("✻ Pondering… (12s · ↑ 1.2k tokens · esc to interrupt)", "Pondering…"),
            ("✢ Moseying… (1m 3s · ↓ 2.6k tokens · esc to interrupt)", "Moseying…"),
            ("✳ Cogitating… (esc to interrupt)", "Cogitating…"),
            ("✶ Schlepping… (34s · ↓ 2.1k tokens · thinking)", "Schlepping…"),
            ("✽ Clauding… (3s · esc to interrupt · ctrl+t to show todos)", "Clauding…"),
            ("· Thinking… (0s · esc to interrupt)", "Thinking…"),
            ("* Puttering… (5s · esc to interrupt)", "Puttering…"),
            ("   ✻ Brewing… (2h 1m · esc to interrupt)", "Brewing…"),
            ("✻ Pondering… (12s", "Pondering…") // a narrow pane cuts the status
        ]
        for (line, verb) in samples {
            XCTAssertEqual(ClaudeSpinnerVerb.verb(line: line), verb, line)
        }
    }

    func testCustomCyrillicAndThreeDotVerbs() {
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Размышляю… (4s · esc to interrupt)"), "Размышляю…")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✶ Shipping the fix… (8s · esc to interrupt)"), "Shipping the fix…")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Pondering... (12s · esc to interrupt)"), "Pondering…", "three dots read as one ellipsis")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Вжух… (esc to interrupt)"), "Вжух…")
    }

    func testOtherLinesAreNotTheSpinner() {
        let lines = [
            "",
            "Loading… (12s · esc to interrupt)", // no glyph
            "✻ Pondering…", // no status
            "✻ Pondering… (done)", // a status that is neither a time nor the interrupt key
            "✻ Worked for 1m 3s", // the finished turn's line
            "✻Pondering… (12s · esc to interrupt)", // glyph glued to the word
            "⏺ I'm looking… (12s · esc to interrupt)", // the agent's text bullet
            "- item… (5s)", // a list item
            "• Working (3s • esc to interrupt)", // Codex
            "✻ … (12s · esc to interrupt)", // no word
            "✻ Pondering (12s · esc to interrupt)", // no ellipsis
            "✻ " + String(repeating: "a", count: ClaudeSpinnerVerb.maxLength + 1) + "… (1s · esc to interrupt)"
        ] + promptBox
        for line in lines {
            XCTAssertNil(ClaudeSpinnerVerb.verb(line: line), line)
        }
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ " + String(repeating: "a", count: ClaudeSpinnerVerb.maxLength)
                                                  + "… (1s · esc to interrupt)")?.count, ClaudeSpinnerVerb.maxLength + 1)
    }

    func testScreenReadsTheBottomSpinnerAboveThePromptBox() {
        let screen = [
            "⏺ Earlier output: ✻ Fake… (1s · esc to interrupt)",
            "✻ Stale… (1s · esc to interrupt)",
            "⏺ Read(SessionFeed.swift)",
            "  ⎿  Read 120 lines",
            "",
            "✽ Noodling… (41s · ↑ 3.4k tokens · esc to interrupt)",
            "  ⎿  Tip: press shift+tab to switch modes",
            ""
        ] + promptBox
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: screen), "Noodling…")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: []), "an empty screen")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: promptBox), "the prompt box alone")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: ["• Working (3s • esc to interrupt)", "› ", ""]), "a Codex screen")
    }

    // MARK: - Kept for the turn

    private let start = Date(timeIntervalSince1970: 1_800_000_000)
    private func live(_ turnAt: Date?, active: Bool = true, conversation: String = "c1") -> SessionFeedLive {
        SessionFeedLive(observedAt: start, conversation: conversation, turnAt: turnAt, turnActive: active)
    }

    func testMissedReadKeepsTheWordUntilTheTurnChanges() {
        var memory = SpinnerVerbMemory()
        memory.update(read: nil, live: live(start))
        XCTAssertNil(memory.verb, "no word read yet: Working…")
        memory.update(read: "Pondering…", live: live(start))
        XCTAssertEqual(memory.verb, "Pondering…")
        memory.update(read: nil, live: live(start))
        XCTAssertEqual(memory.verb, "Pondering…", "one missed read does not flicker back")
        memory.update(read: "Noodling…", live: live(start))
        XCTAssertEqual(memory.verb, "Noodling…", "a new word on the screen replaces it")
        memory.update(read: nil, live: live(start + 30))
        XCTAssertNil(memory.verb, "a new turn drops the old word")
        memory.update(read: "Brewing…", live: live(start + 30))
        memory.update(read: nil, live: live(start + 30, conversation: "c2"))
        XCTAssertNil(memory.verb, "a new conversation drops it")
        memory.update(read: "Brewing…", live: live(start + 30, conversation: "c2"))
        memory.update(read: "Brewing…", live: live(start + 30, active: false))
        XCTAssertNil(memory.verb, "an ended turn drops it")
        memory.update(read: "Brewing…", live: nil)
        XCTAssertNil(memory.verb)
    }

    // MARK: - The live line

    private func row(_ snapshot: SessionFeedLive, verb: String?) -> WorkchatLivePresentation.Row? {
        WorkchatLivePresentation.row(snapshot: snapshot, error: nil, loaded: true, working: true, stateAt: start,
                                     now: start + 1, verb: verb)
    }

    func testLineShowsTheWordElseWorking() throws {
        let word = try XCTUnwrap(row(live(start), verb: "Pondering…"))
        XCTAssertEqual(word.text, "Pondering…")
        XCTAssertEqual(word.accessibilityText, "Working: Pondering…")
        XCTAssertEqual(word.elapsed, "0:01", "the turn timer stays")
        let fallback = try XCTUnwrap(row(live(start), verb: nil))
        XCTAssertEqual(fallback.text, WorkchatLivePresentation.working)
        XCTAssertNil(fallback.accessibilityText)
        XCTAssertEqual(row(live(start, active: false), verb: "Pondering…")?.text, WorkchatLivePresentation.working,
                       "no word once the turn is over")
    }

    func testToolAndStepsTextWinOverTheWord() throws {
        let action = SessionLiveAction(id: "t", tool: "Read", summary: "a.swift", startedAt: start)
        var snapshot = live(start)
        snapshot.current = action
        let current = try XCTUnwrap(row(snapshot, verb: "Pondering…"))
        XCTAssertEqual(current.text, "a.swift")
        XCTAssertNil(current.accessibilityText)
        snapshot.current = nil
        snapshot.latest = action
        XCTAssertEqual(row(snapshot, verb: "Pondering…")?.text, "Last · a.swift")
        snapshot.steps = [action]
        let steps = try XCTUnwrap(row(snapshot, verb: "Pondering…"))
        XCTAssertEqual(steps.text, WorkchatLivePresentation.turnSummary(1))
        XCTAssertNil(steps.accessibilityText)
    }

    func testFailedReadShowsUnavailableNotTheWord() {
        let failed = WorkchatLivePresentation.row(snapshot: live(start), error: "boom", loaded: true, working: true,
                                                  stateAt: start, now: start + 1, verb: "Pondering…")
        XCTAssertEqual(failed?.text, WorkchatLivePresentation.unavailable)
        XCTAssertNil(failed?.accessibilityText)
    }
}
