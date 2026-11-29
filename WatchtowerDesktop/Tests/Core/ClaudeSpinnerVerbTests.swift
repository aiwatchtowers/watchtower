import XCTest
@testable import WatchtowerCore

final class ClaudeSpinnerVerbTests: XCTestCase {
    private let promptBox = [
        "╭──────────────────────────────────────────────╮",
        "│ > fix the build                              │",
        "╰──────────────────────────────────────────────╯",
        "  ? for shortcuts                ⏵⏵ accept edits on"
    ]

    /// Claude Code's newer prompt: rules above and below the `>` line.
    private let rulePrompt = [
        "────────────────────────────────────────────────",
        "> ",
        "────────────────────────────────────────────────",
        "  ⏵⏵ accept edits on (shift+tab to cycle)"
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
            ("● Pondering… (3s · esc to interrupt)", "Pondering…"), // reduced motion
            (" ✻ Brewing… (2h 1m · esc to interrupt)", "Brewing…"), // column 1
            ("✻ Pondering…", "Pondering…"), // the early-turn form, no status yet
            ("✻ Pondering…   ", "Pondering…"),
            ("✻ Pondering… (12s", "Pondering…"), // a narrow pane cuts the status
            ("✻ Pondering… (thinking)", "Pondering…"), // a narrow pane's status
            ("✻ Pondering… (thinking · 12s)", "Pondering…"),
            ("✻ Pondering… (12s · esc to…", "Pondering…") // cut after the status's own ellipsis
        ]
        for (line, verb) in samples {
            XCTAssertEqual(ClaudeSpinnerVerb.verb(line: line), verb, line)
        }
    }

    func testCustomCyrillicParenthesisedAndThreeDotVerbs() {
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Размышляю… (4s · esc to interrupt)"), "Размышляю…")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✶ Shipping the fix… (8s · esc to interrupt)"), "Shipping the fix…")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Pondering... (12s · esc to interrupt)"), "Pondering…", "three dots read as one ellipsis")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Вжух… (esc to interrupt)"), "Вжух…")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Checking (tests)… (12s · esc to interrupt)"), "Checking (tests)…")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Checking (tests)…"), "Checking (tests)…")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Wait... for it… (3s)"), "Wait... for it…", "an ellipsis inside the word")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(line: "✻ Wait… for it…"), "Wait… for it…")
        XCTAssertNil(ClaudeSpinnerVerb.verb(line: "✻ Wait... for " + String(repeating: "a", count: ClaudeSpinnerVerb.maxLength) + "… (3s)"),
                     "the length cap holds for a word with an inner ellipsis")
        XCTAssertNil(ClaudeSpinnerVerb.verb(line: "✻ Wait... for it… (done)"), "and so does the status check")
    }

    func testOtherLinesAreNotTheSpinner() {
        let lines = [
            "",
            "Loading… (12s · esc to interrupt)", // no glyph
            "✻ Pondering… (done)", // a status that is neither a time nor the interrupt key
            "✻ Pondering… and more", // text after the word
            "✻ Pondering…. (1s · esc to interrupt)",
            "✻ Worked for 1m 3s", // the finished turn's line
            "✻Pondering… (12s · esc to interrupt)", // glyph glued to the word
            "   ✻ Brewing… (2h · esc to interrupt)", // indented past column 1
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

    func testScreenReadsTheSpinnerJustAboveThePromptBox() {
        let screen = [
            "⏺ Read(SessionFeed.swift)",
            "  ⎿  Read 120 lines",
            "",
            "✽ Noodling… (41s · ↑ 3.4k tokens · esc to interrupt)",
            "  ⎿  ☐ Write the parser",
            "     ☐ Wire the store",
            ""
        ]
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: screen + promptBox), "Noodling…")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: screen + rulePrompt), "Noodling…", "the rule-drawn prompt")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: ["⏺ Sure.", "", "✻ Pondering…", ""] + rulePrompt), "Pondering…",
                       "the early-turn form in the status area")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: []), "an empty screen")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: promptBox), "the prompt box alone")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: ["• Working (3s • esc to interrupt)", "› ", ""]), "a Codex screen")
    }

    func testOnlyTheLiveBoxAtTheBottomAnchorsTheStatusArea() {
        // A prompt box quoted earlier in the transcript, a stale spinner above it.
        let quoted = ["✻ Stale… (1s · esc to interrupt)", ""] + promptBox.prefix(3) + [
            "",
            "⏺ That was the old prompt.",
            "  ⎿  Read 3 lines",
            "  ⎿  Read 4 lines",
            "  ⎿  Read 5 lines",
            "  ⎿  Read 6 lines",
            ""
        ]
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: quoted + ["✽ Noodling… (41s · esc to interrupt)", ""] + rulePrompt),
                       "Noodling…", "the live spinner above the real box")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: quoted + ["⏺ Done.", ""] + rulePrompt), "no live spinner")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: quoted), "an old box and no live one: the last rows rule, no spinner there")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: quoted + ["✻ Pondering… (2s · esc to interrupt)"]), "Pondering…",
                       "no live box: the last rows still count")
        let footer = ["  ? for shortcuts", "  Context left until auto-compact: 9%", "  ⧉ In SessionFeed.swift", "  ✓ Update installed"]
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: ["✻ Pondering… (3s · esc to interrupt)", ""] + promptBox.prefix(3) + footer),
                       "Pondering…", "hint rows under the live box")
    }

    /// A box with a spinner line under it was quoted in the output: the
    /// bottom rows, not the rows above that box, hold the newer word.
    func testABoxWithASpinnerUnderItIsNotTheLiveBox() {
        let screen = ["✻ Stale… (1s · esc to interrupt)", ""] + promptBox.prefix(3) + ["", "✽ Noodling… (5s · esc to interrupt)"]
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: screen), "Noodling…")
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: Array(screen.dropLast()) + ["✽ Noodling…"]), "Noodling…", "the bare form too")
    }

    func testTranscriptLinesHigherUpAreNeverTheWord() {
        let transcript = [
            "✻ Stale… (1s · esc to interrupt)",
            "✻ Pondering…",
            "",
            "⏺ Done. The build passes.",
            ""
        ]
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: transcript + promptBox), "no live spinner above the box")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: transcript + rulePrompt))
        // No prompt box on screen: only the last rows of the bottom block count.
        XCTAssertEqual(ClaudeSpinnerVerb.verb(in: ["⏺ Sure.", "", "✻ Pondering… (2s · esc to interrupt)", ""]), "Pondering…")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: ["✻ Stale… (1s · esc to interrupt)", "a", "b", "c", ""]),
                     "past the fallback rows")
        XCTAssertNil(ClaudeSpinnerVerb.verb(in: ["✻ Stale… (1s · esc to interrupt)", "", "⏺ Later output", ""]),
                     "an earlier block")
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
        XCTAssertEqual(WorkchatLivePresentation.textLabel(word, verb: "Pondering…"), "Working: Pondering…")
        XCTAssertEqual(word.elapsed, "0:01", "the turn timer stays")
        let fallback = try XCTUnwrap(row(live(start), verb: nil))
        XCTAssertEqual(fallback.text, WorkchatLivePresentation.working)
        XCTAssertEqual(WorkchatLivePresentation.textLabel(fallback, verb: nil), WorkchatLivePresentation.working)
        XCTAssertEqual(row(live(start, active: false), verb: "Pondering…")?.text, WorkchatLivePresentation.working,
                       "no word once the turn is over")
        XCTAssertTrue(WorkchatLivePresentation.showsVerb(live(start)))
        XCTAssertFalse(WorkchatLivePresentation.showsVerb(live(start, active: false)))
    }

    func testToolAndStepsTextWinOverTheWord() throws {
        let action = SessionLiveAction(id: "t", tool: "Read", summary: "a.swift", startedAt: start)
        var snapshot = live(start)
        snapshot.current = action
        let current = try XCTUnwrap(row(snapshot, verb: "Pondering…"))
        XCTAssertEqual(current.text, "a.swift")
        XCTAssertEqual(WorkchatLivePresentation.textLabel(current, verb: "Pondering…"), "a.swift")
        XCTAssertFalse(WorkchatLivePresentation.showsVerb(snapshot), "no screen read while a tool runs")
        snapshot.current = nil
        snapshot.latest = action
        XCTAssertEqual(row(snapshot, verb: "Pondering…")?.text, "Last · a.swift")
        XCTAssertFalse(WorkchatLivePresentation.showsVerb(snapshot))
        snapshot.steps = [action]
        let steps = try XCTUnwrap(row(snapshot, verb: "Pondering…"))
        XCTAssertEqual(steps.text, WorkchatLivePresentation.turnSummary(1))
        XCTAssertEqual(WorkchatLivePresentation.textLabel(steps, verb: "Pondering…"), steps.text)
        snapshot.latest = nil
        XCTAssertFalse(WorkchatLivePresentation.showsVerb(snapshot), "steps show instead")
    }

    func testFailedReadShowsUnavailableNotTheWord() throws {
        let failed = try XCTUnwrap(WorkchatLivePresentation.row(snapshot: live(start), error: "boom", loaded: true, working: true,
                                                                stateAt: start, now: start + 1, verb: "Pondering…"))
        XCTAssertEqual(failed.text, WorkchatLivePresentation.unavailable)
        XCTAssertEqual(WorkchatLivePresentation.textLabel(failed, verb: "Pondering…"), WorkchatLivePresentation.unavailable)
    }
}
