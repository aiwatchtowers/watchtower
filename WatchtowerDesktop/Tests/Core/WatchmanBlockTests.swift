import XCTest
@testable import WatchtowerCore

/// What holds a blocked task, as Go says it, and where the panel puts the task (spec 2026-12-25-watchman-fewer-handoffs,
/// part 3, #1397).
final class WatchmanBlockTests: XCTestCase {
    private func item(_ json: String, stage: String = "code") throws -> WatchmanProgress.Item {
        try JSONDecoder().decode(WatchmanProgress.Item.self, from: Data(
            #"{"target_id":6,"title":"Trial run","stage":"\#(stage)","blocked":true,"block":\#(json)}"#.utf8))
    }

    private func goldenData() throws -> Data {
        var url = URL(fileURLWithPath: #filePath)
        for _ in 0..<4 { url.deleteLastPathComponent() }
        url.appendPathComponent("internal/watchmangoal/testdata/progress.json")
        return try Data(contentsOf: url)
    }

    private func goldenProgress() throws -> WatchmanProgress { try JSONDecoder().decode(WatchmanProgress.self, from: goldenData()) }

    func testGoldenProgressDecodes() throws {
        let progress = try goldenProgress()
        let blocks = progress.items.compactMap(\.block)
        XCTAssertEqual(blocks.map(\.row), [0, 1, 1, 2, 3, 4, 5, 6, 5, 0, 1, 6, 4])
        XCTAssertEqual(progress.items.filter(\.blocked).count, blocks.count, "every blocked task says what holds it")
        XCTAssertEqual(blocks.map(\.buttons), [
            [.goOn], [.allow, .deny], [.deny], [.answer], [.decide], [.done, .cant], [], [.ask, .unblock],
            [.goOn, .keep], [.startAgain], [.retry, .deny], [.send], []
        ])
        XCTAssertEqual(blocks.map(\.needsOwner), [false, true, true, true, true, true, false, true, true, false, true, true, false])
        XCTAssertEqual(blocks.map(\.startVerb), blocks.indices.map { $0 == 9 ? "go-on" : "" })
        // The golden has them once the buttons' branch is merged.
        if blocks.contains(where: { !$0.key.isEmpty }) {
            XCTAssertEqual(Set(blocks.map(\.key)).subtracting([""]).count, blocks.count, "every block has its own key")
        }
        let stop = blocks[1]
        XCTAssertEqual(stop.lines, ["Run this command?"])
        XCTAssertEqual(stop.itemID, 31)
        XCTAssertEqual(stop.command, "git send-pack origin trial")
        XCTAssertTrue(stop.showCommand)
        XCTAssertEqual(stop.note, "The agent did not use it in time.")
        XCTAssertEqual(stop.reason, "Stopped at 08:00: a push that skips the checks")
        XCTAssertEqual(stop.since, AutomationDates.parse("2026-12-10T08:00:00Z"))
        XCTAssertEqual(blocks[2].prefill, "Name the pull request.")
        XCTAssertEqual(blocks[3].askID, 41)
        XCTAssertEqual(blocks[5].agentWords, "The share needs your password.")
        XCTAssertNil(progress.block, "the goal itself is not held")
    }

    /// The golden holds every button Go can send (`TestProgressJSON_HoldsEveryButton`); read raw, since the model drops
    /// one it does not know.
    func testEveryButtonOfGoIsKnown() throws {
        struct Raw: Decodable {
            struct Item: Decodable { let block: Block? }
            struct Block: Decodable { let buttons: [String]? } // swiftlint:disable:this discouraged_optional_collection
            let items: [Item]
        }
        let raw = try JSONDecoder().decode(Raw.self, from: goldenData())
        XCTAssertEqual(Set(raw.items.flatMap { $0.block?.buttons ?? [] }), Set(WatchmanBlock.Button.allCases.map(\.rawValue)))
    }

    func testProgressWithoutBlockDecodes() throws {
        let old = try JSONDecoder().decode(WatchmanProgress.Item.self, from: Data(
            #"{"target_id":6,"title":"Trial run","stage":"code","blocked":true}"#.utf8))
        XCTAssertNil(old.block)
        let row = try XCTUnwrap(WatchmanPanelPlan(tasks: [old]).inWork.first)
        XCTAssertEqual(row.stage, .needsYou, "an older tower does not say who it waits for")
        XCTAssertNil(row.note)
    }

    /// A block that does not read loses itself, never the progress; an unknown button is dropped.
    func testBadBlockKeepsTheProgress() throws {
        XCTAssertNil(try item(#"{"row":"one","needs_owner":true,"lines":[]}"#).block)
        XCTAssertNil(try item("null").block)
        XCTAssertEqual(try item(#"{"row":4,"needs_owner":true,"lines":["Sign in."],"buttons":["snooze","done"]}"#).block?.buttons,
                       [.done])
        XCTAssertEqual(try item(#"{"row":5,"needs_owner":false,"lines":["Waits."],"buttons":null}"#).block?.buttons, [])
        let progress = try JSONDecoder().decode(WatchmanProgress.self, from: Data("""
            {"target_id":4,"met":0,"total":1,"merged":0,"tasks":0,"running":0,"rounds_today":0,"decisions":0,
            "corrections":0,"items":[],"timeline":[],"block":7}
            """.utf8))
        XCTAssertNil(progress.block)
    }

    func testStageFromBlock() throws {
        let owner = try item(#"{"row":4,"needs_owner":true,"lines":["Sign in.","Then go on."],"buttons":["done"]}"#)
        let waits = try item(#"{"row":5,"needs_owner":false,"lines":["Waits for #6, Trial run."],"buttons":[]}"#)
        let merged = try item(#"{"row":4,"needs_owner":true,"lines":["Sign in."],"buttons":["done"]}"#, stage: "merged")
        let plan = WatchmanPanelPlan(tasks: [waits, merged, owner])
        XCTAssertEqual(plan.inWork.map(\.number), [3, 1], "needs you before waiting")
        XCTAssertEqual(plan.inWork.map(\.stage), [.needsYou, .waiting])
        XCTAssertEqual(plan.inWork.map(\.note), ["Sign in.", "Waits for #6, Trial run."], "the first line")
        XCTAssertEqual(plan.merged.map(\.note), [nil])
        XCTAssertEqual(plan.counts[.waiting], 1)
        XCTAssertEqual(plan.counts[.needsYou], 1)
    }

    /// A held goal without tasks is the one row in work, and no task in any count.
    func testHeldGoalIsARowAndNoTask() {
        let goal = WatchmanProgress.Item(goal: 4, title: "Ship it", block: .init(row: 4, lines: ["Sign in."]))
        let plan = WatchmanPanelPlan(tasks: [], goal: goal)
        XCTAssertEqual(plan.inWork.map(\.id), [4])
        XCTAssertEqual(plan.inWork.map(\.number), [nil])
        XCTAssertEqual(plan.inWork.map(\.note), ["Sign in."])
        XCTAssertEqual(plan.total, 0)
    }

    /// The key says whether it is the same question, whatever a title in its text became.
    func testKeyNamesTheQuestion() throws {
        XCTAssertEqual(try item(#"{"key":"key-25","row":4,"needs_owner":true,"lines":["Sign in."]}"#).block?.key, "key-25")
        XCTAssertEqual(try item(#"{"row":4,"needs_owner":true,"lines":["Sign in."]}"#).block?.key, "")
        func step(_ key: String, _ line: String, buttons: [WatchmanBlock.Button] = [.done]) -> WatchmanBlock {
            WatchmanBlock(row: 5, key: key, lines: [line], buttons: buttons)
        }
        XCTAssertTrue(step("dep:6", "#6, Trial, is finished. Go on?").asksTheSame(as: step("dep:6", "#6, Trial run, is finished. Go on?")))
        XCTAssertFalse(step("step:1", "Sign in.").asksTheSame(as: step("step:2", "Sign in.")))
        XCTAssertFalse(step("step:1", "Sign in.").asksTheSame(as: step("step:1", "Sign in.", buttons: [.startAgain])))
        XCTAssertFalse(step("", "Sign in.").asksTheSame(as: step("", "Sign out.")))
    }

    // MARK: - The journal's row

    private func stop(
        text: String = "rm -r /srv/trial-export",
        key: Bool = true,
        pull: String = "",
        target: Int64 = 6,
        ended: Bool = false,
        outcome: String = "parked"
    ) -> WatchmanBlock? {
        WatchmanBlock(stopped: WatchmanItem(
            id: 31, sessionID: 5, targetID: target, kind: "guard", outcome: outcome, createdAt: Date(timeIntervalSince1970: 0),
            hasGuardKey: key, guardText: text, mergePR: pull, sessionEnded: ended))
    }

    func testStoppedItem() {
        let plain = stop()
        XCTAssertEqual(plain?.lines, ["Run this command?"])
        XCTAssertEqual(plain?.command, "rm -r /srv/trial-export")
        XCTAssertEqual(plain?.showCommand, true, "no plain question: the command stands under it")
        XCTAssertEqual(plain?.buttons, [.allow, .deny])
        XCTAssertEqual(plain?.itemID, 31)
        XCTAssertEqual(plain?.reason, "Stopped by the guard", "no limit stored")
        XCTAssertNil(stop(key: false), "without a key it cannot be answered")
        XCTAssertNil(stop(text: ""))
        XCTAssertNil(stop(outcome: "answered"))
        XCTAssertEqual(stop(text: #"{"tool":"Write","cwd":"/srv","word":"","call":"{\"path\":\"/etc/hosts\"}"}"#)?.command,
                       #"Write: {"path":"/etc/hosts"}"#)
    }

    /// `guard show`: a block that does not read, or is of another item, is left out; the rest stays.
    func testShownStops() throws {
        let shown = try WatchmanBlock.shown(Data(#"""
            {"blocks":[{"item":31,"block":{"row":1,"needs_owner":true,"lines":["Delete trial-export?"],"item_id":31,
            "buttons":["allow","deny"]}},{"item":32,"block":{"row":"?"}},{"item":33,"block":{"row":1,"needs_owner":true,
            "lines":["Publish a release?"],"item_id":34}}]}
            """#.utf8))
        XCTAssertEqual(shown.keys.sorted(), [31])
        XCTAssertEqual(shown[31]?.lines, ["Delete trial-export?"])
        XCTAssertThrowsError(try WatchmanBlock.shown(Data("no such verb".utf8)))
    }

    func testStoppedItemOfAnEndedSession() {
        XCTAssertEqual(stop(ended: true)?.buttons, [.startAgain, .deny])
        XCTAssertEqual(stop(target: 0, ended: true)?.buttons, [.deny], "no task to start on")
        XCTAssertEqual(stop(ended: true)?.note, "The agent's session has ended. A new one will ask again.")
    }

    /// Without a stored head a merge has no Allow.
    func testStoppedMerge() {
        // Go stores nothing for a merge it cannot read.
        XCTAssertEqual(stop(text: "gh pr merge")?.buttons, [.deny])
        XCTAssertEqual(stop(text: #"{"tool":"mcp__github__merge_pull_request","call":"{}"}"#)?.buttons, [.deny])
        func merge(_ json: String) -> WatchmanBlock? { stop(text: "gh pr merge 48", pull: json) }
        XCTAssertEqual(merge(#"{"number":48,"head":"a1","error":""}"#)?.buttons, [.allow, .deny])
        XCTAssertEqual(merge(#"{"number":48,"head":"","error":""}"#)?.buttons, [.deny])
        XCTAssertEqual(merge(#"{"number":48,"head":"","error":""}"#)?.note, "Reading the pull request…")
        let failed = merge(#"{"number":48,"head":"","error":"GitHub does not answer"}"#)
        XCTAssertEqual(failed?.buttons, [.retry, .deny])
        XCTAssertEqual(failed?.note, "Could not read pull request #48: GitHub does not answer")
        for unnamed in [#"{"number":0}"#, "not json"] {
            XCTAssertEqual(merge(unnamed)?.lines, ["The agent did not say which pull request."])
            XCTAssertEqual(merge(unnamed)?.buttons, [.deny])
            XCTAssertEqual(merge(unnamed)?.prefill, "Name the pull request.")
        }
        XCTAssertEqual(merge(#"{"number":48,"head":"b2","moved":true,"base":"main","default":"main"}"#)?.lines,
                       ["Pull request #48 has new commits. Merge it as it is now?"])
        XCTAssertEqual(merge(#"{"number":48,"head":"b2","moved":true,"base":"release/1","default":"main"}"#)?.lines,
                       ["Run this command?"], "another base is more than new commits")
        XCTAssertEqual(merge(#"{"number":48,"head":"b2","moved":true,"base_moved":true,"base":"main","default":"main"}"#)?.lines,
                       ["Run this command?"], "it goes into main now")
    }

    func testCopy() {
        XCTAssertEqual(WatchmanBlock.Button.allCases.map(WatchmanSessionCopy.button), [
            "Allow", "Don't allow…", "Answer", "Decide", "Done", "Can't do it…", "Ask the agent", "Keep waiting", "Send",
            "Try again", "Unblock…", "Go on", "Start the agent again"
        ])
        XCTAssertEqual(WatchmanSessionCopy.actionFailed("the database is busy"), "Could not do it: the database is busy")
        XCTAssertEqual(WatchmanSessionCopy.actionFailed("Could not read pull request #48: no answer"),
                       "Could not read pull request #48: no answer")
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = .gmt
        let since = Date(timeIntervalSince1970: 1_796_889_600) // 2026-12-10T08:00:00Z
        XCTAssertEqual(WatchmanSessionCopy.blockedSince(since, now: since + 3600, calendar: utc), "Blocked since 08:00")
        XCTAssertEqual(WatchmanSessionCopy.blockedSince(since, now: since + 86_400, calendar: utc), "Blocked since 10 Dec, 08:00")
    }
}
