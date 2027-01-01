import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Every string of the arming controls (`WatchmanArmingCopy`): the spec's
/// verbatim copy (§2, §5, D21, D47) and the builder's lines.
final class WatchmanArmingCopyTests: XCTestCase {
    private typealias Copy = WatchmanArmingCopy

    private static let utc: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .current
        return calendar
    }()

    private static let since = AutomationDates.parse("2026-11-17T01:40:00Z")

    func testDraftFlags() {
        typealias Scope = WatchmanArmScope
        XCTAssertEqual(Scope.session(5).draftFlags(goalTarget: 9), ["--session", "5", "--target", "9"])
        XCTAssertEqual(Scope.session(5).draftFlags(goalTarget: 0), ["--session", "5"])
        XCTAssertEqual(Scope.target(9).draftFlags(goalTarget: 9), ["--target", "9"])
        XCTAssertEqual(Scope.target(9).draftFlags(goalTarget: 0), ["--target", "9"])
    }

    func testSpecCopyIsVerbatim() {
        XCTAssertEqual(Copy.handTo, "Watchman")
        XCTAssertEqual(Copy.takeBack, "Take back")
        XCTAssertEqual(Copy.trayHandAll, "Hand all running sessions to Watchman")
        XCTAssertEqual(Copy.analyticsLine, "Agent analytics turned on — Watchman learns from your sessions")
        XCTAssertEqual(Copy.protectionWarning,
                       "main is not protected on GitHub — an agent's gh pr merge cannot be stopped here")
        XCTAssertEqual(Copy.daemonStopped, "Watchman is not running — the daemon is stopped")
        XCTAssertEqual(Copy.daemonStopped, WatchmanJournalCopy.daemonStopped)
    }

    /// One way out for the hint over the hidden terminal, the answer's
    /// notice and ⌃`'s help: it names only what the session can be taken
    /// back with.
    func testTakeBackFirstFollowsTheArming() {
        let own = WatchmanArmedState(arming: .direct(since: nil), ownRow: true)
        XCTAssertEqual(Copy.takeBackFirst(own, note: "Press Return"), "Take back first. Press Return")
        XCTAssertEqual(Copy.takeBackFirst(own), "Watchman has this session — Take back to switch")

        let target = WatchmanArmedState(arming: .viaTarget(since: nil), targets: [7])
        XCTAssertEqual(Copy.takeBackFirst(target, note: "Press Return"), "Take #7 back on its panel first. Press Return")
        XCTAssertEqual(Copy.takeBackFirst(target), "Take #7 back on its panel first.")

        let both = WatchmanArmedState(arming: .viaTarget(since: nil), ownRow: true, targets: [7])
        XCTAssertEqual(Copy.takeBackFirst(both, note: "Press Return"),
                       "Take back both this session and #7 (on its panel) first. Press Return")
        XCTAssertEqual(Copy.takeBackFirst(both), "Take back both this session and #7 (on its panel) first.")
    }

    /// Each armed target over a session keeps it Watchman's by itself, so
    /// every text names all of them.
    func testEveryCoveringTargetIsNamed() {
        let covered = WatchmanArmedState(arming: .viaTarget(since: nil), targets: [7, 4])
        XCTAssertEqual(Copy.takeBackFirst(covered, note: "Press Return"), "Take #7 and #4 back on their panels first. Press Return")
        let own = WatchmanArmedState(arming: .viaTarget(since: nil), ownRow: true, targets: [7, 4])
        XCTAssertEqual(Copy.takeBackFirst(own), "Take back this session, #7 and #4 (on their panels) first.")
        XCTAssertEqual(Copy.viaTargetHelp(targets: [7, 4, 9], direct: false),
                       "Handed over through #7, #4 and #9 — take #7, #4 and #9 back on their panels")
        XCTAssertEqual(Copy.viaTargetHelp(targets: [7, 4], direct: true),
                       "Handed over through #7, #4 and directly — Take back here removes the direct hand-over; "
                           + "take #7 and #4 back on their panels")
        XCTAssertEqual(Copy.takeBackDirectHelp(targets: [7, 4]),
                       "Takes back only this session's own hand-over; #7 and #4 still hand it to Watchman")
        XCTAssertEqual(Copy.alsoThroughTargets([7, 4]), "Also handed over through #7 and #4: take them back on their panels too")
        XCTAssertEqual(Copy.targetsStillArmed([7, 4]),
                       "#7 and #4 are still handed over: take them back on their panels too, "
                           + "or Watchman keeps working on it")
    }

    /// A sub-session covered through the session above it: the spec's strings (2026-12-29-watchman-manager §4.3a).
    func testThroughSessionCopyIsVerbatim() {
        let plain = WatchmanArmedState(arming: .viaSession(since: nil), through: .init(session: 12))
        XCTAssertEqual(Copy.throughHelp(plain), "Handed over through session 12 — take it back there")
        XCTAssertEqual(Copy.takeBackFirst(plain, note: "Press Return"), "Take session 12 back first. Press Return")

        let under = WatchmanArmedState(arming: .viaSession(since: nil), through: .init(session: 12, targets: [4]))
        XCTAssertEqual(Copy.throughHelp(under), "Handed over through session 12, under #4 — take #4 back on its panel")
        XCTAssertEqual(Copy.takeBackFirst(under), "Take #4 back on its panel first.")
        let both = WatchmanArmedState.Through(session: 12, targets: [4, 7])
        XCTAssertEqual(Copy.throughSessionHelp(both, direct: false),
                       "Handed over through session 12, under #4 and #7 — take #4 and #7 back on their panels")

        let own = WatchmanArmedState(arming: .direct(since: nil), ownRow: true, through: .init(session: 12, targets: [4]))
        XCTAssertEqual(Copy.throughHelp(own), "Handed over through session 12 and directly — Take back here removes the "
            + "direct hand-over; take session 12 back there")
        XCTAssertEqual(Copy.takeBackFirst(own), "Take back both this session and session 12 first.")
        XCTAssertEqual(Copy.alsoThroughSession(12), "Also handed over through session 12: take it back there too")
        XCTAssertEqual(Copy.takeBackDirectHelp(session: 12),
                       "Takes back only this session's own hand-over; session 12 still hands it to Watchman")

        XCTAssertEqual(WatchmanSessionCopy.throughSession(under), "Session 12")
        XCTAssertNil(WatchmanSessionCopy.throughSession(.init(arming: .viaTarget(since: nil), targets: [7])))
        XCTAssertNil(Copy.throughHelp(.init(arming: .direct(since: nil), ownRow: true)))
    }

    /// The sessions a check-in replaced go and come back with this one, in Go's words (`watchmangoal.ReleasedLine`,
    /// `RestoredLine`); a reply without the keys says nothing.
    func testReleasedAndRestoredLines() throws {
        func taken(_ json: String) throws -> String? {
            try JSONDecoder().decode(WatchmanDisarmReply.self, from: Data(json.utf8)).notice
        }
        XCTAssertEqual(try taken(#"{"ok":true,"released":[12,13]}"#), "Released with it: session 12, session 13")
        XCTAssertEqual(try taken(#"{"ok":true,"released":[12],"sidecar_error":"disk full"}"#),
                       "Released with it: session 12\n\(Copy.takeBackSidecarNote)")
        XCTAssertNil(try taken(#"{"ok":true}"#))
        let undone = try JSONDecoder().decode(WatchmanArmReply.self, from: Data(#"{"ok":true,"restored":[12]}"#.utf8))
        XCTAssertEqual(Copy.armedNotice(undone), "Back with Watchman too: session 12")
    }

    /// The tuning spec's instruction copy (§2, §3), verbatim.
    func testInstructionCopyIsVerbatim() {
        XCTAssertEqual(Copy.fieldLabel, "Instruction for Watchman (optional)")
        XCTAssertEqual(Copy.placeholder, "What this session is for, what to prefer, what to leave to you — "
            + "e.g. \"ship task 3 only; ask me before touching the schema\"")
        XCTAssertEqual(Copy.shortTitle, "Hand to Watchman")
        XCTAssertEqual(Copy.handOver, "Hand over")
        XCTAssertEqual(Copy.cancel, "Cancel")
        XCTAssertEqual(Copy.editTitle, "Instruction for Watchman")
        XCTAssertEqual(Copy.save, "Save")
        XCTAssertEqual(Copy.instructionButton, "Instruction…")
        XCTAssertEqual(Copy.instructionIcon, "text.quote")
        XCTAssertEqual(Copy.retry, "Retry")
        XCTAssertEqual(Copy.saveFailed("the database is busy — try again"),
                       "Could not save: the database is busy — try again")
        XCTAssertEqual(Copy.counter(1912), "1912 / 2000")
        XCTAssertEqual(Copy.learningLine(WatchmanEstimate(decisions: 1850, needLabels: 1200, tokens: 1_600_000)),
                       "Watchman learns this workbench first (about 1 850 decisions). Questions asked meanwhile wait "
                           + "and are decided once it finishes — or answer them yourself.")
        XCTAssertEqual(Copy.learningLine(nil),
                       "Watchman learns this workbench first. Questions asked meanwhile wait "
                           + "and are decided once it finishes — or answer them yourself.")
    }

    /// The counter shows past 1800 characters as Go counts them (trimmed,
    /// runes); the field keeps at most 2000.
    func testCounterAndClip() {
        XCTAssertNil(Copy.counter(for: String(repeating: "a", count: 1800)))
        XCTAssertNil(Copy.counter(for: "  " + String(repeating: "a", count: 1800) + "\n"), "edges are trimmed")
        XCTAssertEqual(Copy.counter(for: String(repeating: "a", count: 1801)), "1801 / 2000")
        XCTAssertEqual(Copy.counter(for: String(repeating: "é", count: 1900)), "1900 / 2000")
        XCTAssertEqual(Copy.clipped(String(repeating: "a", count: 2100)).count, 2000)
        XCTAssertEqual(Copy.clipped("ship task 3"), "ship task 3")
        // Counted as the counter and Go count: the edges do not use the budget.
        let padded = "\n  " + String(repeating: "a", count: 2000) + "  \n"
        XCTAssertEqual(Copy.clipped(padded), padded)
        XCTAssertEqual(Copy.clipped("  " + String(repeating: "a", count: 2001)), "  " + String(repeating: "a", count: 2000))
        XCTAssertEqual(Copy.instructionUnread, "Watchman's stored instruction could not be read, so an empty one "
            + "would erase it unseen — type the new instruction, or Cancel")
        XCTAssertTrue(Copy.armInProgress.hasPrefix("Watchman is still handing this over or taking it back"))
    }

    /// The strip chip while learning (tuning spec §3), and its percent:
    /// `min(99, written*100/estimated)` while the first pass runs, 99 while
    /// only the relabel pass is left, none once learned or while off.
    func testStripLearningAndItsPercent() throws {
        XCTAssertEqual(Copy.stripLearning(percent: 42), "Watchman · learning 42%")
        XCTAssertEqual(Copy.stripLearning(percent: 0), "Watchman · learning 0%")

        func row(_ learning: String?, enabled: Bool = true) throws -> WatchmanWorkbenchStatus {
            let enabledAt = enabled ? #""2026-11-20T08:00:00Z""# : "null"
            return try JSONDecoder().decode(WatchmanWorkbenchStatus.self, from: Data(#"""
                {"workbench":1,"name":"acme-api","enabled_at":\#(enabledAt),"analytics_on":true,"running":false,
                 "learning":\#(learning ?? "null")}
                """#.utf8))
        }
        XCTAssertEqual(try row(#"{"written":340,"estimated":1850,"done":false}"#).learningPercent, 18)
        XCTAssertEqual(try row(#"{"written":777,"estimated":1850,"done":false}"#).learningPercent, 42)
        XCTAssertEqual(try row(#"{"written":2000,"estimated":1850,"done":false}"#).learningPercent, 99,
                       "never 100 while not done")
        XCTAssertEqual(try row(#"{"written":12,"estimated":0,"done":false}"#).learningPercent, 0, "no estimate")
        XCTAssertEqual(try row(#"{"written":300,"estimated":320,"done":true,"relabel_pending":40}"#).learningPercent, 99,
                       "learned, relabel left: still learning")
        XCTAssertNil(try row(#"{"written":317,"estimated":320,"done":true,"relabel_pending":0}"#).learningPercent)
        XCTAssertNil(try row(nil, enabled: false).learningPercent, "Watchman is not on")
        XCTAssertEqual(try row(nil).learningPercent, 0, "on, no learning row yet")

        let status = WatchmanStatusFixtures.status(WatchmanStatusFixtures.learning)
        XCTAssertEqual(status.learningPercents, [2: 18], "acme-web is not on: left out")
        XCTAssertEqual(WatchmanStatusFixtures.status(WatchmanStatusFixtures.results).learningPercents, [:])
    }

    func testSubject() {
        XCTAssertEqual(Copy.subject(.session(41), title: "Ship task 3"), "#41 Ship task 3")
        XCTAssertEqual(Copy.subject(.session(41), title: nil), "Session 41")
        XCTAssertEqual(Copy.subject(.target(4), title: ""), "Target #4")
        XCTAssertEqual(Copy.subject(.target(4), title: "Billing plan"), "#4 Billing plan")
    }

    func testBuilderCopy() {
        XCTAssertEqual(Copy.limitsLine, "Merging to main, messages to people and releases stay yours: Watchman parks them.")
        XCTAssertEqual(Copy.limitsLineMergesMain, "Messages to people and releases stay yours: Watchman parks them.")
        // Spec §5 item 4: the sheet names the residual risks and points to the guide's list.
        XCTAssertEqual(Copy.residualRisk, "Not caught: deleting files outside the worktree from a script, "
            + "or messaging people from a script with its own token; more in Hand a session to Watchman in the guide.")
        XCTAssertTrue(Copy.sheetBody.hasPrefix("Watchman answers for you in the sessions you hand it"))
        XCTAssertEqual(Copy.sheetTitle("acme-api"), "Hand acme-api to Watchman?")
        XCTAssertEqual(Copy.targetUnarmedCaption(target: 1820),
                       "Watchman answers for you in every session under #1820 until you take it back.")
        XCTAssertEqual(Copy.targetArmedCaption(target: 1820),
                       "Answers for you in every session under #1820: the running ones and the ones started under it.")
        XCTAssertEqual(Copy.armFailed("no row"), "Couldn't hand it to Watchman: no row")
        XCTAssertEqual(Copy.takeBackFailed("busy"), "Couldn't take it back: busy")
        XCTAssertTrue(Copy.handHelp.contains("the Inbox's Watchman journal"))
        XCTAssertEqual(Copy.viaTargetHelp(targets: [4], direct: false), "Handed over through #4 — take #4 back on its panel")
        XCTAssertEqual(Copy.viaTargetHelp(targets: [4], direct: true),
                       "Handed over through #4 and directly — Take back here removes the direct hand-over; "
                           + "take #4 back on its panel")
        XCTAssertEqual(Copy.nothingToHandOver, "Nothing to hand over: no agent session is running")
        XCTAssertTrue(Copy.updateCLI.hasPrefix("Update Watchtower's command-line tool"))
        XCTAssertEqual(Copy.sessionsChanged, "The sessions to hand over changed since this opened — this is the new set.")
        XCTAssertTrue(Copy.sidecarNote.hasPrefix("Handed to Watchman"))
    }

    /// `since` is the arming time on the owner's clock, 24-hour; no mode
    /// word (tuning D8).
    func testSinceFormatsTheArmingTime() {
        XCTAssertEqual(Copy.stripArmed(since: Self.since, calendar: Self.utc), "Watchman · since 01:40")
        XCTAssertEqual(Copy.stripArmed(since: nil), "Watchman · on")
        XCTAssertEqual(Copy.targetArmed(since: Self.since, calendar: Self.utc),
                       "Watchman has this target · since 01:40")
        XCTAssertEqual(Copy.targetArmed(since: nil), "Watchman has this target")
        var berlin = Self.utc
        berlin.timeZone = TimeZone(identifier: "Europe/Berlin") ?? .current
        XCTAssertEqual(Copy.since(Self.since, calendar: berlin), "since 02:40")
        XCTAssertEqual(Copy.since(AutomationDates.parse("2026-11-17T23:05:00Z"), calendar: Self.utc), "since 23:05")
        XCTAssertEqual(Copy.since(nil), "on")
        XCTAssertFalse(Copy.stripArmed(since: Self.since).contains("Sleep"))
    }

    func testTrayStatusLine() throws {
        XCTAssertNil(Copy.trayStatus(nil))
        let off = WatchmanStatus(workbenches: [], daemon: .running)
        XCTAssertEqual(Copy.trayStatus(off), "Watchman · Off")
        let armed = WatchmanStatus(workbenches: [], daemon: .running, mode: .sleep, modeSince: Self.since,
                                   armed: [WatchmanArmedEntry(scope: .target, id: 4)],
                                   armedSessions: [3, 5, 7].map { WatchmanArmedSession(id: $0, target: 4) })
        XCTAssertEqual(Copy.trayStatus(armed, calendar: Self.utc), "Watchman · since 01:40 · 3 sessions")
        let one = WatchmanStatus(workbenches: [], daemon: .unknown, mode: .sleep, modeSince: Self.since,
                                 armed: [WatchmanArmedEntry(scope: .session, id: 3)], armedSessions: [WatchmanArmedSession(id: 3)])
        XCTAssertEqual(Copy.trayStatus(one, calendar: Self.utc), "Watchman · since 01:40 · 1 session")
        let stopped = WatchmanStatus(workbenches: [], daemon: .stopped, mode: .sleep, modeSince: Self.since,
                                     armed: [WatchmanArmedEntry(scope: .session, id: 3)], armedSessions: [WatchmanArmedSession(id: 3)])
        XCTAssertEqual(Copy.trayStatus(stopped), Copy.daemonStopped)
    }

    /// A count of sessions with Watchman counts those with no umbrella (D3): a hand-over with two sub-sessions is one.
    func testTrayStatusCountsEachGoalOnce() {
        func line(_ armings: [Int64: WatchmanArmedState]?, sessions: [Int64]) -> String? {
            Copy.trayStatus(WatchmanStatus(workbenches: [], daemon: .running, mode: .sleep, modeSince: Self.since,
                                           armed: [WatchmanArmedEntry(scope: .session, id: 1)],
                                           armedSessions: sessions.map { WatchmanArmedSession(id: $0) }),
                            armings: armings, calendar: Self.utc)
        }
        func shows(_ goal: Int64, umbrella: Int64? = nil) -> WatchmanArmedState {
            .init(arming: .direct(since: nil), goal: .init(met: 0, total: 1), goalTarget: goal, umbrella: umbrella)
        }
        let one: [Int64: WatchmanArmedState] = [1: shows(100), 2: shows(100, umbrella: 1), 3: shows(100, umbrella: 1)]
        XCTAssertEqual(line(one, sessions: [1, 2, 3]), "Watchman · since 01:40 · 1 session")
        var more = one
        more[4] = .init(arming: .viaSession(since: nil), through: .init(session: 1))
        XCTAssertEqual(line(more, sessions: [1, 2, 3, 4]), "Watchman · since 01:40 · 2 sessions", "one with no goal counts")
        more[5] = shows(200)
        more[6] = shows(200, umbrella: 5)
        XCTAssertEqual(line(more, sessions: [1, 2, 3, 4, 5, 6]), "Watchman · since 01:40 · 3 sessions", "two goals")
        XCTAssertEqual(line(nil, sessions: [1, 2, 3]), "Watchman · since 01:40 · 3 sessions", "the arming is not read yet")
    }

    /// A first time: the D21 line and the learning line (the estimate in it,
    /// said once);
    /// always the limits and the residual risk; the warning line only when
    /// `protection_warning` is non-empty.
    func testSheetContent() {
        let estimate = WatchmanEstimate(decisions: 1850, needLabels: 1200, tokens: 1_600_000)
        let first = WatchmanArmReply(
            firstTime: true, estimate: estimate, protectionWarning: Copy.protectionWarning,
            hooksWarning: "guard cannot be installed in /tmp/acme-a\nguard cannot be installed in /tmp/acme-b")
        let content = WatchmanArmSheetContent(workbench: "acme-api", reply: first)
        XCTAssertEqual(content.mode, .firstTime)
        XCTAssertEqual(content.title, "Hand acme-api to Watchman?")
        XCTAssertEqual(content.body, Copy.sheetBody)
        XCTAssertEqual(content.lines.map(\.text), [
            Copy.analyticsLine,
            "Watchman learns this workbench first (about 1 850 decisions). Questions asked meanwhile wait "
                + "and are decided once it finishes — or answer them yourself.",
            Copy.limitsLine, Copy.residualRisk
        ])
        XCTAssertEqual(content.warnings, [Copy.protectionWarning, "guard cannot be installed in /tmp/acme-a",
                                          "guard cannot be installed in /tmp/acme-b"])
        XCTAssertEqual([content.cancel, content.confirm], ["Cancel", "Hand over"])
        XCTAssertEqual([content.fieldLabel, content.placeholder], [Copy.fieldLabel, Copy.placeholder])

        let learned = WatchmanArmSheetContent(workbench: "acme-api", reply: WatchmanArmReply(protectionWarning: ""))
        XCTAssertEqual(learned.lines.map(\.text), [Copy.limitsLine, Copy.residualRisk])
        XCTAssertEqual(learned.lines(mergesMain: false), learned.lines)
        XCTAssertEqual(learned.lines(mergesMain: true).map(\.text), [Copy.limitsLineMergesMain, Copy.residualRisk])
        XCTAssertEqual(learned.warnings, [])
    }

    /// Each hand-over's sheet: the short one names its subject only; a
    /// warning still opens the first-time one; the tray lists its sessions
    /// and shows the lines only when its check asks; edit says Save.
    func testSheetModes() {
        typealias Content = WatchmanArmSheetContent
        let short = Content.handOver(.session(41), workbench: "acme-api", reply: WatchmanArmReply(),
                                     subject: "#41 Ship task 3", sessions: ["#41 Ship task 3"])
        XCTAssertEqual(short.mode, .short)
        XCTAssertEqual(short.title, "Hand to Watchman")
        XCTAssertEqual(short.subject, "#41 Ship task 3")
        XCTAssertNil(short.body)
        XCTAssertEqual([short.lines.count, short.sessions.count, short.warnings.count], [0, 0, 0])

        let warned = Content.handOver(.target(4), workbench: "acme-api",
                                      reply: WatchmanArmReply(protectionWarning: Copy.protectionWarning),
                                      subject: "#4 Billing", sessions: [])
        XCTAssertEqual(warned.mode, .firstTime)
        XCTAssertEqual(warned.title, "Hand acme-api to Watchman?")
        XCTAssertEqual(warned.warnings, [Copy.protectionWarning])
        XCTAssertNil(warned.subject)

        let tray = Content.handOver(.allRunning, workbench: nil, reply: WatchmanArmReply(sessions: [1, 2]),
                                    subject: "", sessions: ["#1 a", "#2 b"])
        XCTAssertEqual(tray.mode, .tray)
        XCTAssertEqual(tray.title, "Hand to Watchman")
        XCTAssertEqual(tray.sessions, ["#1 a", "#2 b"])
        XCTAssertEqual(tray.lines, [])
        let trayFirst = Content.handOver(.allRunning, workbench: nil, reply: WatchmanArmReply(firstTime: true),
                                         subject: "", sessions: ["#1 a"])
        XCTAssertEqual(trayFirst.lines.first?.text, Copy.analyticsLine)

        let edit = Content.edit(subject: "#41 Ship task 3")
        XCTAssertEqual(edit.mode, .edit)
        XCTAssertEqual([edit.title, edit.confirm, edit.cancel], ["Instruction for Watchman", "Save", "Cancel"])
        XCTAssertEqual(edit.lines, [])
    }

    func testNeedsSheetOnFirstTimeOrAWarning() {
        XCTAssertFalse(WatchmanArmReply().needsSheet)
        XCTAssertTrue(WatchmanArmReply(firstTime: true).needsSheet)
        XCTAssertTrue(WatchmanArmReply(protectionWarning: Copy.protectionWarning).needsSheet)
        XCTAssertTrue(WatchmanArmReply(hooksWarning: "guard cannot be installed").needsSheet)
    }

    /// The tray's line for sessions on projects without approvers (spec §5).
    func testLeftOutReviewsLine() {
        XCTAssertEqual(Copy.leftOutReviewsLine(1), "1 running session is on a project where you have not chosen who "
            + "approves, so it is left out. Hand it over from the session itself.")
        XCTAssertEqual(Copy.leftOutReviewsLine(2), "2 running sessions are on projects where you have not chosen who "
            + "approves, so they are left out. Hand each over from the session itself.")
        XCTAssertEqual(WatchmanLeftOut(noGoal: 1, mergingUnset: 1, reviewsUnset: 2).lines,
                       [Copy.leftOutLine(1), Copy.leftOutReviewsLine(2), Copy.leftOutMergingLine(1)])
        XCTAssertFalse(WatchmanLeftOut(reviewsUnset: 1).isEmpty)
        XCTAssertEqual(Copy.reviewsQuestion, "Who approves on this project")
        XCTAssertEqual(Copy.reviewsUnread("database is locked"),
                       "Could not read who approves on this project: database is locked")
        XCTAssertEqual(Copy.reviewsSetElsewhere, "Who approves was set elsewhere. Check it, then hand over again.")
        XCTAssertEqual(Copy.reviewsToChoose,
                       "Choose who approves the design, the spec and the plan, then hand over again.")
    }
}
