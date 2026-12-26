import Foundation
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The Always-on host section's states (UI spec §2.1, §2.2, §6) over
/// `aoh status --json` and `aoh accounts --json`.
@MainActor
final class AlwaysOnHostScreenTests: XCTestCase {
    typealias Model = AlwaysOnHostModel

    private func model(_ cli: ScriptedHubCLI, streamer: FakeAOHStreamer? = nil) -> Model {
        Model(cli: cli, streamer: streamer ?? FakeAOHStreamer()) { AOHFixture.now }
    }

    func testFailedReadShowsTheCLISentenceWithRetry() async {
        let cli = ScriptedHubCLI()
        cli.fail(AlwaysOnHostCLI.statusArgs, stderr: "Error: the hub did not answer on its control socket")
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.state, .error("The hub did not answer on its control socket."))
    }

    /// An older CLI with no `aoh` verb answers `{}`-like: not linked, so Empty.
    func testOlderHubWithNoAOHBlockShowsEmpty() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, "{}")
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.state, .ready)
        XCTAssertTrue(model.showsEmpty)
        XCTAssertNil(model.host)
        XCTAssertFalse(model.emptyMovesToRelay)
        XCTAssertFalse(cli.invocations.contains(AlwaysOnHostCLI.accountsArgs), "no accounts read without a host")
    }

    func testICloudMacEmptyWarnsOfTheRelayMove() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false))
        let model = model(cli)
        await model.load(hubOn: true, iCloud: true)
        XCTAssertTrue(model.emptyMovesToRelay)
        model.openLink()
        XCTAssertEqual(model.link?.relayMoveWarning, Model.iCloudLine)
    }

    /// D1: with Mobile sync off the section shows only a linked host.
    func testMobileSyncOffHidesTheSectionWithoutAHost() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false))
        let model = model(cli)
        await model.load(hubOn: false, iCloud: false)
        XCTAssertEqual(model.state, .hidden)
    }

    func testOffLinkedShowsTheLastReportAndNoAccounts() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        let model = model(cli)
        await model.load(hubOn: false, iCloud: false)
        XCTAssertEqual(model.state, .ready)
        XCTAssertEqual(model.host?.chip, .mobileOff)
        XCTAssertEqual(model.host?.line, Model.offLine)
        XCTAssertEqual(model.host?.reasons.map(\.text).first?.hasPrefix("As of "), true)
        XCTAssertTrue(model.accountRows.isEmpty)
        XCTAssertFalse(cli.invocations.contains(AlwaysOnHostCLI.accountsArgs), "accounts go through the hub")
    }

    func testStandbyRowAndDetail() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.host?.chip, .standby)
        XCTAssertEqual(model.host?.name, "Pi at home")
        XCTAssertTrue(model.host?.detail.hasPrefix("Raspberry Pi · linked ") == true)
        XCTAssertTrue(model.host?.detail.hasSuffix(" · version 1.42.0") == true)
        XCTAssertEqual(model.host?.aiCaption, Model.aiKey)
        XCTAssertNil(model.accountsNotice)
    }

    func testHoldingHandbackAndAway() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = model(cli)

        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(block: AOHFixture.block(holder: "aoh", llmRoute: "plan")))
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.host?.chip, .holding)
        XCTAssertEqual(model.host?.line, Model.holdingLine)
        XCTAssertEqual(model.host?.aiWarning, Model.aiPlanWarning)

        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(block: AOHFixture.block(holder: "aoh", handback: true)))
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.host?.chip, .handback)

        // D8: no heartbeat for over 5 min while it holds: Away, sign-ins off.
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(block: AOHFixture.block(holder: "aoh", lastSeen: -6 * 60)))
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.host?.chip, .away)
        XCTAssertNotNil(model.accountsNotice)
        XCTAssertTrue(model.signInsOff)
    }

    func testStaleListTurnsSignInsOff() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts(asOf: -11 * 60))
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertTrue(model.accountsNotice?.hasPrefix("As of ") == true)
        XCTAssertTrue(model.accountsNotice?.hasSuffix(": the host is away. Sign-ins wait until it is back.") == true)
        XCTAssertTrue(model.signInsOff)
    }

    func testReasonLinesInTheSpecOrder() throws {
        let block = AOHFixture.block(
            reasons: ["removed_suspected", "clock_unsynced", "format_mismatch", "relay_unavailable", "llm_route_refused",
                      "account_unmapped", "reseeding", "needs_relay", "llm_login_expired"],
            peerVersion: "1.40.0", stalled: ["Slack · acme"], backgroundAI: "paused")
        let parsed = try JSONDecoder().decode(AlwaysOnHostCLI.Block.self, from: Data(block.utf8))
        let lines = Model.reasonLines(parsed, now: AOHFixture.now)
        XCTAssertEqual(lines.map(\.text), [
            "The always-on host runs 1.40.0, update it. It does not take over until then.",
            lines[1].text,
            "The host's clock is off, so it waits. Turn on time sync (NTP) on the host.",
            "The always-on host needs an API key.",
            "The AI sign-in on the always-on host expired. Sign in again in the host's console, or add an API key.",
            "The always-on host can't take over: this Mac's relay account refused the lease.",
            "Changes for Slack · acme wait until it is signed in on the always-on host.",
            "Copying the workspace to the host again…",
            "The host lost access to the workspace and is waiting. If you removed it, run watchtower aoh unlink on the host.",
            "Background AI is paused on the host: it keeps syncing, the briefing waits. Run watchtower ai background allow on the host."
        ])
        XCTAssertTrue(lines[1].text.hasPrefix("The host has not reached the relay since "))
        XCTAssertEqual(lines[0].guide, .update)
        XCTAssertEqual(lines[3].tone, .error)
    }

    /// A host behind this Mac without format_mismatch: "update it", no second sentence.
    func testOlderHostAsksForAnUpdate() {
        var block = AlwaysOnHostCLI.Block()
        block.version = "1.42.0"
        block.peerVersion = "1.41.9"
        XCTAssertEqual(Model.reasonLines(block, now: AOHFixture.now).map(\.text), ["The always-on host runs 1.41.9, update it."])
        XCTAssertFalse(Model.versionBehind("1.42.0", "1.42.0"))
        XCTAssertFalse(Model.versionBehind("1.43.0", "1.42.0"))
        XCTAssertFalse(Model.versionBehind("dev", "1.42.0"), "an unknown version is not called old")
        XCTAssertTrue(Model.versionBehind("v1.9", "1.10"))
    }

    func testWaitingChipWhenTheHostLostAccess() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(block: AOHFixture.block(holder: "aoh", reasons: ["removed_suspected"])))
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.host?.chip, .waiting)
    }

    func testAccountAndConnectionRows() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts(google: "revoked"))
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.accountRows.map(\.title), ["Slack · acme", "Google · owner@example.com", "Jira · acme"])
        XCTAssertEqual(model.accountRows.map(\.caption), [Model.signedIn, Model.lostSignIn, Model.notOnHost])
        // Only Google signs in on the host in Phase 1.
        XCTAssertEqual(model.accountRows.map(\.action), [nil, Model.signInAgainTitle, nil])
        // §2.5: the host's own connections first, then this Mac's not on the host.
        XCTAssertEqual(model.connectionRows.map(\.title), ["Linear", "Notion"])
        XCTAssertEqual(model.connectionRows.map(\.caption), [Model.signedIn, Model.onThisMacOnly])
        XCTAssertEqual(model.connectionRows.map(\.action), [nil, Model.signInTitle])
    }

    /// A Mac connection whose sign-in the host lost stays among the host's own.
    func testLostConnectionStaysWithTheHostsOwn() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts(connection: "revoked"))
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.connectionRows.map(\.title), ["Notion", "Linear"])
        XCTAssertEqual(model.connectionRows.first?.caption, Model.lostSignIn)
    }

    /// `aoh status` names no link id: a host with no report yet may be a host
    /// linked since, so host A, then no report, then host B shows none of A's.
    func testAHostWithoutReportBetweenTwoHostsForgetsTheOld() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.accountRows.count, 3)
        cli.answer(AlwaysOnHostCLI.statusArgs, #"{"linked":true,"role":"primary","status":null,"removed":[]}"#)
        cli.fail(AlwaysOnHostCLI.accountsArgs, stderr: "Error: the hub did not answer")
        await model.load(hubOn: true, iCloud: false)
        XCTAssertTrue(model.accountRows.isEmpty, "no report: the old host's list is not shown")
    }

    /// The first report after none is the same host: its list stays.
    func testFirstReportKeepsTheSameHostsList() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, #"{"linked":true,"role":"primary","status":null,"removed":[]}"#)
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.accountRows.count, 3)
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.fail(AlwaysOnHostCLI.accountsArgs, stderr: "Error: the hub did not answer")
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.accountRows.count, 3, "the same host keeps its last list")
    }

    /// A host-only connection the host lost is not shown as signed in.
    func testHostOnlyConnectionShowsItsState() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts(connection: "signed_in")
            .replacingOccurrences(of: #""state":"signed_in""#, with: #""state":"revoked""#))
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.connectionRows.map(\.title), ["Notion", "Linear"])
        XCTAssertEqual(model.connectionRows.map(\.caption), [Model.signedIn, Model.lostSignIn])
        XCTAssertEqual(model.connectionRows.last?.tone, .warning)
    }

    /// The host has not reported: Go sends `found:false` with a zero `as_of`.
    func testHostNotReportedYet() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts(google: "unknown", connection: "unknown")
            .replacingOccurrences(of: #""found":true"#, with: #""found":false"#)
            .replacingOccurrences(of: AOHFixture.time(-20), with: "0001-01-01T00:00:00Z"))
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.accountsNotice, "The host has not reported yet. Sign-ins wait until it does.")
        let google = model.accountRows.first { $0.id == .account(source: "google", id: 2) }
        XCTAssertEqual(google?.caption, Model.notReported)
        XCTAssertNil(google?.action)
    }

    /// A kept list ages while `aoh accounts` keeps failing: sign-ins go off after 10 min.
    func testKeptListAgesWithThisMacsClock() async {
        var clock = AOHFixture.now
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(block: AOHFixture.block(lastSeen: 0)))
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = Model(cli: cli, streamer: FakeAOHStreamer()) { clock }
        await model.load(hubOn: true, iCloud: false)
        XCTAssertNil(model.accountsNotice)
        cli.fail(AlwaysOnHostCLI.accountsArgs, stderr: "Error: the relay did not answer")
        clock = clock.addingTimeInterval(Model.staleAfter)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertNotNil(model.accountsNotice, "the kept list is older than 10 min now")
        XCTAssertTrue(model.signInsOff)
    }

    /// Another host linked since the last read: the old host's list is not shown for it.
    func testAnotherHostDropsTheOldList() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.accountRows.count, 3)
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(block: AOHFixture.block()
            .replacingOccurrences(of: AOHFixture.time(-86400 * 3), with: AOHFixture.time(-60))))
        cli.fail(AlwaysOnHostCLI.accountsArgs, stderr: "Error: the hub is off")
        await model.load(hubOn: true, iCloud: false)
        XCTAssertTrue(model.accountRows.isEmpty)
        XCTAssertEqual(model.accountsError, "The hub is off.")
    }

    /// The tab goes: the link sheet's `aoh accept` child stops with it.
    func testLeavingTheTabStopsTheLinkSheet() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false))
        let streamer = FakeAOHStreamer()
        let model = model(cli, streamer: streamer)
        await model.load(hubOn: true, iCloud: false)
        model.openLink()
        model.link?.code = "ABCD-EFGH"
        await model.link?.submit()
        XCTAssertEqual(streamer.sessions.count, 1)
        model.disappeared()
        XCTAssertNil(model.link)
        XCTAssertTrue(streamer.last.stopped)
    }

    /// Two reads overlap: the older one, answering last, is not shown.
    func testAnOlderReadAnsweringLateIsDropped() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(unlinking: "rotate"))
        let model = model(cli)
        let gate = AsyncStream<Void>.makeStream()
        let calls = AOHCallCounter()
        cli.onRun = { args in
            guard args == AlwaysOnHostCLI.statusArgs, await calls.next() == 1 else { return }
            for await _ in gate.stream { break }
        }
        let old = Task { await model.load(hubOn: true, iCloud: false) }
        await untilTurn { cli.invocations.count == 1 }
        // The removal ends; the next read finds the host removed.
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status(linked: false, removed: AOHFixture.removedOne))
        await model.load(hubOn: true, iCloud: false)
        XCTAssertNil(model.removal)
        gate.continuation.yield()
        await old.value
        XCTAssertNil(model.removal, "the old read's Removing… does not come back")
        XCTAssertEqual(model.removedHosts.count, 1)
    }

    /// A failed accounts read keeps the last report; with none it says why.
    func testAccountsReadFailureKeepsTheLastList() async {
        let cli = ScriptedHubCLI()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.fail(AlwaysOnHostCLI.accountsArgs, stderr: "Error: the hub is off")
        let model = model(cli)
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(model.accountsError, "The hub is off.")
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        await model.load(hubOn: true, iCloud: false)
        XCTAssertNil(model.accountsError)
        cli.fail(AlwaysOnHostCLI.accountsArgs, stderr: "Error: the hub is off")
        await model.load(hubOn: true, iCloud: false)
        XCTAssertNil(model.accountsError)
        XCTAssertEqual(model.accountRows.count, 3)
    }

    /// The Mobile screen drives the section: a hand-over hides it, a read loads it.
    func testMobileSettingsModelLoadsTheSection() async {
        let cli = ScriptedHubCLI()
        cli.status(AOHFixture.hubOn)
        cli.phones("[]")
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts())
        let host = model(cli)
        let mobile = MobileSettingsModel(cli: cli, alwaysOnHost: host)
        await mobile.load()
        XCTAssertEqual(host.state, .ready)
        XCTAssertEqual(host.host?.chip, .standby)
    }

    /// A help button links into the release tag, so a wrong page stays a 404 for good.
    func testGuideLinksOpenTheAlwaysOnHostPages() {
        for guide in [Model.Guide.setUpPi, .update, .fixClock] {
            XCTAssertTrue(guide.url.path.hasSuffix("/guide/start/always-on-host.md"), "\(guide)")
        }
        for guide in [Model.Guide.addKey, .setUpAI] {
            XCTAssertTrue(guide.url.path.hasSuffix("/guide/start/always-on-host-ai.md"), "\(guide)")
        }
    }
}
