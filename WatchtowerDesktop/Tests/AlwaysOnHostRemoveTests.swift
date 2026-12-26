import Foundation
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// Remove Always-on Host and It Is Gone for Good (UI spec §2.7, §6) over
/// `aoh unlink --json --stream` (Task 35).
@MainActor
final class AlwaysOnHostRemoveTests: XCTestCase {
    typealias Model = AlwaysOnHostModel

    private var cli: ScriptedHubCLI!
    private var streamer: FakeAOHStreamer!

    private func loaded() async -> Model {
        cli = ScriptedHubCLI()
        streamer = FakeAOHStreamer()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = Model(cli: cli, streamer: streamer) { AOHFixture.now }
        await model.load(hubOn: true, iCloud: false)
        return model
    }

    private func streamUp(_ count: Int = 1) async {
        await untilTurn { self.streamer.sessions.count >= count }
    }

    func testConfirmThenRemovingWhileWaitingThenRemoved() async {
        let model = await loaded()
        model.pendingRemove = true
        XCTAssertTrue(streamer.started.isEmpty, "the confirmation runs nothing")
        model.pendingRemove = false
        let run = Task { await model.remove() }
        await streamUp()
        XCTAssertEqual(streamer.started, [["aoh", "unlink", "--json", "--stream"]])
        XCTAssertTrue(model.busy)
        streamer.last.push(#"{"event":"step","step":"handback"}"#)
        streamer.last.push(#"{"event":"waiting","until":"\#(AOHFixture.time(900))"}"#)
        await untilObserved {
            if case .running(let lines, _) = model.removal { return lines.count == 2 }
            return false
        }
        guard case let .running(lines, canRetry) = model.removal else { return XCTFail("not removing") }
        XCTAssertEqual(lines[0], "Bringing back what the host did…")
        XCTAssertTrue(lines[1].hasPrefix("Waiting for the always-on host until "))
        XCTAssertFalse(canRetry, "this window's stream follows it")
        XCTAssertTrue(model.accountRows.isEmpty, "no sign-ins while it is removed")

        streamer.last.push(#"{"event":"waiting_relay"}"#)
        await untilObserved { model.removal == .running(lines: ["Removing… waiting for the relay."], canRetry: false) }

        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false, removed: AOHFixture.removedOne))
        streamer.last.push(#"{"event":"done","ok":true,"removed":{"name":"Pi at home","removed_at":"2027-01-15T08:00:00Z"}}"#)
        streamer.last.end()
        await run.value
        XCTAssertNil(model.removal)
        XCTAssertNil(model.host)
        XCTAssertFalse(model.showsEmpty)
        XCTAssertEqual(model.removedHosts, [.init(id: "wl-1", name: "Pi at home")])
        XCTAssertFalse(model.busy)
    }

    func testFailureShowsTheReasonAndRetryResumes() async {
        let model = await loaded()
        let run = Task { await model.remove() }
        await streamUp()
        // The removal stays recorded: the read after the failure still says `unlinking`.
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(unlinking: "rotate"))
        streamer.last.push(#"{"event":"error","reason":"the relay did not answer"}"#)
        streamer.last.push(#"{"event":"done","ok":false,"error":"failed","reason":"the relay refused the removal record"}"#)
        streamer.last.end()
        await run.value
        XCTAssertEqual(model.removal, .failed("Couldn't remove the host: The relay refused the removal record."))
        XCTAssertFalse(model.busy)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.removal, .failed("Couldn't remove the host: The relay refused the removal record."),
                       "a refresh keeps the sentence while the removal stays recorded")

        // Retry runs `aoh unlink` again: it resumes the recorded removal.
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false, removed: AOHFixture.removedOne))
        let retry = Task { await model.remove() }
        await streamUp(2)
        XCTAssertEqual(streamer.started.last, AlwaysOnHostCLI.unlinkArgs)
        streamer.last.push(#"{"event":"done","ok":true,"removed":{"name":"Pi at home"}}"#)
        streamer.last.end()
        await retry.value
        XCTAssertNil(model.removal)
        XCTAssertEqual(model.removedHosts.count, 1)
    }

    /// The CLI dies mid-way: the removal goes on in the daemon; the row says so with Retry.
    func testStreamEndingWithoutDoneFails() async {
        let model = await loaded()
        let run = Task { await model.remove() }
        await streamUp()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(unlinking: "rotate"))
        streamer.last.end()
        await run.value
        // The next read finds the removal recorded: Removing… with Retry.
        XCTAssertEqual(model.removal, .running(lines: ["Taking the host's access away…"], canRetry: true))
    }

    /// The CLI dies before anything was recorded: the sentence with Retry.
    func testStreamEndingWithNothingRecordedFails() async {
        let model = await loaded()
        let run = Task { await model.remove() }
        await streamUp()
        streamer.last.failureText = "Watchtower stopped."
        streamer.last.end()
        await run.value
        XCTAssertEqual(model.removal, .failed("Couldn't remove the host: Watchtower stopped."))
    }

    /// The read after the CLI died fails: no verdict yet; the next read that
    /// is shown finds the removal recorded and says Removing…, not a failure.
    func testDiedWithoutVerdictWaitsForAShownRead() async {
        let model = await loaded()
        let run = Task { await model.remove() }
        await streamUp()
        cli.fail(AlwaysOnHostCLI.statusArgs, stderr: "Error: the hub did not answer")
        streamer.last.failureText = "Watchtower stopped."
        streamer.last.end()
        await run.value
        XCTAssertNil(model.removal)
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(unlinking: "rotate"))
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.removal, .running(lines: ["Taking the host's access away…"], canRetry: true))
    }

    /// A Remove that never started says nothing of a removal recorded later
    /// (from the terminal): that one shows its steps.
    func testStartFailureGivesWayToALaterRecordedRemoval() async {
        let model = await loaded()
        streamer.startError = CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: no such file")
        await model.remove()
        guard case .failed = model.removal else { return XCTFail("no failure shown") }
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(unlinking: "grants"))
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.removal, .running(lines: [Model.stepLine("grants")], canRetry: true))
    }

    /// A removed row's It Is Gone for Good failing does not make the live
    /// host's start failure own a removal recorded later from the terminal.
    func testGoneForGoodLeavesTheLiveRemoveFailureAlone() async {
        cli = ScriptedHubCLI()
        streamer = FakeAOHStreamer()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(removed: AOHFixture.removedOne))
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = Model(cli: cli, streamer: streamer) { AOHFixture.now }
        await model.load(hubOn: true, iCloud: false)
        streamer.startError = CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: no such file")
        await model.remove()
        guard case .failed = model.removal else { return XCTFail("no failure shown") }
        streamer.startError = nil
        guard let removed = model.removedHosts.first else { return XCTFail("no removed host") }
        let run = Task { await model.goneForGood(removed) }
        await streamUp()
        streamer.last.push(#"{"event":"done","ok":false,"error":"failed","reason":"the relay did not answer"}"#)
        streamer.last.end()
        await run.value
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(unlinking: "grants", removed: AOHFixture.removedOne))
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.removal, .running(lines: [Model.stepLine("grants")], canRetry: true))
    }

    /// A Remove's verdict still pending (its CLI died, the read after it
    /// failed) survives a removed row's It Is Gone for Good.
    func testGoneForGoodKeepsThePendingRemoveVerdict() async {
        cli = ScriptedHubCLI()
        streamer = FakeAOHStreamer()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(removed: AOHFixture.removedOne))
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = Model(cli: cli, streamer: streamer) { AOHFixture.now }
        await model.load(hubOn: true, iCloud: false)
        let remove = Task { await model.remove() }
        await streamUp()
        cli.fail(AlwaysOnHostCLI.statusArgs, stderr: "Error: the hub did not answer")
        streamer.last.failureText = "Watchtower stopped."
        streamer.last.end()
        await remove.value
        XCTAssertNil(model.removal)
        guard let removed = model.removedHosts.first else { return XCTFail("no removed host") }
        let gone = Task { await model.goneForGood(removed) }
        await streamUp(2)
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        streamer.last.push(#"{"event":"done","gone_for_good":true,"ok":true}"#)
        streamer.last.end()
        await gone.value
        XCTAssertEqual(model.removal, .failed("Couldn't remove the host: Watchtower stopped."))
    }

    /// After a restart `aoh status` shows the removal under way: Removing… with Retry.
    func testRestartShowsRemovingFromStatus() async {
        cli = ScriptedHubCLI()
        streamer = FakeAOHStreamer()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(unlinking: "handback"))
        let model = Model(cli: cli, streamer: streamer) { AOHFixture.now }
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.removal, .running(lines: ["Bringing back what the host did…"], canRetry: true))
        XCTAssertFalse(cli.invocations.contains(AlwaysOnHostCLI.accountsArgs))
        XCTAssertFalse(model.busy, "no stream of this window: Retry is on")
    }

    func testStartFailureShowsTheCLISentence() async {
        let model = await loaded()
        streamer.startError = CLIRunnerError.binaryNotFound
        await model.remove()
        guard case .failed(let text) = model.removal else { return XCTFail("not failed") }
        XCTAssertTrue(text.hasPrefix("Couldn't remove the host: "))
    }

    func testGoneForGoodDeletesTheRemovedHostsCopy() async {
        cli = ScriptedHubCLI()
        streamer = FakeAOHStreamer()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false, removed: AOHFixture.removedOne))
        let model = Model(cli: cli, streamer: streamer) { AOHFixture.now }
        await model.load(hubOn: true, iCloud: false)
        guard let removed = model.removedHosts.first else { return XCTFail("no removed host") }
        let run = Task { await model.goneForGood(removed) }
        await streamUp()
        XCTAssertEqual(streamer.started, [["aoh", "unlink", "--gone-for-good", "--link", "wl-1", "--json", "--stream"]])
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false))
        streamer.last.push(#"{"event":"done","gone_for_good":true,"ok":true}"#)
        streamer.last.end()
        await run.value
        XCTAssertTrue(model.removedHosts.isEmpty)
        XCTAssertTrue(model.showsEmpty)
    }

    /// It Is Gone for Good fails: the removed row keeps the sentence, Retry
    /// runs the same `--link`, and a host linked since is not touched.
    func testGoneForGoodFailureStaysOnItsRowAndRetriesThatLink() async {
        cli = ScriptedHubCLI()
        streamer = FakeAOHStreamer()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(removed: AOHFixture.removedOne))
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = Model(cli: cli, streamer: streamer) { AOHFixture.now }
        await model.load(hubOn: true, iCloud: false)
        guard let removed = model.removedHosts.first else { return XCTFail("no removed host") }
        let run = Task { await model.goneForGood(removed) }
        await streamUp()
        XCTAssertEqual(model.goneForGood, ["wl-1": .running(lines: [Model.goneForGoodRunning], canRetry: false)])
        XCTAssertTrue(model.busy)
        XCTAssertNil(model.removal, "the linked host shows no removal")
        streamer.last.push(#"{"event":"done","ok":false,"error":"failed","reason":"the relay did not answer"}"#)
        streamer.last.end()
        await run.value
        XCTAssertEqual(model.goneForGood, ["wl-1": .failed("Couldn't delete the host's copy: The relay did not answer.")])
        XCTAssertNil(model.removal)
        XCTAssertNotNil(model.host)

        let retry = Task { await model.goneForGood(removed) }
        await streamUp(2)
        XCTAssertEqual(streamer.started.last, AlwaysOnHostCLI.goneForGoodArgs(link: "wl-1"))
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        streamer.last.push(#"{"event":"done","gone_for_good":true,"ok":true}"#)
        streamer.last.end()
        await retry.value
        XCTAssertTrue(model.goneForGood.isEmpty)
        XCTAssertTrue(model.removedHosts.isEmpty)
    }

    /// Two removed hosts: deleting one keeps the other's failure and Retry.
    func testOneRemovedRowsFailureOutlivesAnothersDelete() async {
        let two = #"[{"workspace_link_id":"wl-1","role":"primary","name":"Pi at home","#
            + #""removed_at":"2027-01-15T08:00:00Z","zone_delete_at":"2027-02-14T08:00:00Z","gone_for_good":false},"#
            + #"{"workspace_link_id":"wl-2","role":"standby","name":"Office box","#
            + #""removed_at":"2027-01-15T08:00:00Z","zone_delete_at":"2027-02-14T08:00:00Z","gone_for_good":false}]"#
        cli = ScriptedHubCLI()
        streamer = FakeAOHStreamer()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false, removed: two))
        let model = Model(cli: cli, streamer: streamer) { AOHFixture.now }
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.removedHosts.count, 2)
        let first = Task { await model.goneForGood(model.removedHosts[0]) }
        await streamUp()
        streamer.last.push(#"{"event":"done","ok":false,"error":"failed","reason":"the relay did not answer"}"#)
        streamer.last.end()
        await first.value
        let other = model.removedHosts.first { $0.id == "wl-2" }
        let second = Task { if let other { await model.goneForGood(other) } }
        await streamUp(2)
        XCTAssertEqual(model.goneForGood["wl-1"], .failed("Couldn't delete the host's copy: The relay did not answer."))
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false, removed: AOHFixture.removedOne))
        streamer.last.push(#"{"event":"done","gone_for_good":true,"ok":true}"#)
        streamer.last.end()
        await second.value
        XCTAssertEqual(model.goneForGood, ["wl-1": .failed("Couldn't delete the host's copy: The relay did not answer.")])
    }

    /// Busy from the press, before the child is up: a refresh keeps
    /// Removing… and a second Remove starts nothing.
    func testBusyBeforeTheChildIsUp() async {
        let model = await loaded()
        streamer.holdsStarts = true
        let run = Task { await model.remove() }
        await untilTurn { self.streamer.started.count == 1 }
        XCTAssertTrue(model.busy)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.removal, .running(lines: ["Bringing back what the host did…"], canRetry: false))
        await model.remove()
        XCTAssertEqual(streamer.started.count, 1)
        streamer.releaseStarts()
        await streamUp()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false, removed: AOHFixture.removedOne))
        streamer.last.push(#"{"event":"done","ok":true}"#)
        streamer.last.end()
        await run.value
        XCTAssertEqual(streamer.started.count, 1)
        XCTAssertFalse(model.busy)
    }
}
