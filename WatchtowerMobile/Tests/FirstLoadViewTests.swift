import SwiftUI
import UIKit
import WatchtowerE2ETesting
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The first sync after linking (#3549): what `FirstLoadContent` says in each state, and how `FirstLoadView` opens and
/// closes. Hosted screens, no wall-clock wait: the one-second pause is an injected sleep on a `ManualTestClock`.
@MainActor
final class FirstLoadViewTests: XCTestCase {
    private let mac = "Acme Mac"
    private let hubID = TestHub.acme
    private let keepOpen = "Keep Watchtower open. This happens only once."

    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    // MARK: - The content

    func testLoadingTexts() throws {
        let screen = try draw(progress(.loading))

        for text in ["Linked to Acme Mac", "Getting your data from the tower", "1,240 of 2,000", "62%", keepOpen, "Open now"] {
            XCTAssertTrue(screen.labels.contains(text), "\(text): \(screen.labels)")
        }
        XCTAssertEqual(rows(screen.labels), [
            "Workbenches and sessions, loaded", "Inbox, loading", "Calendar and recordings, waiting"
        ])
        XCTAssertTrue(screen.values.contains("62%"), "the bar speaks its percent: \(screen.values)")
        XCTAssertFalse(screen.labels.contains("Try again"))
    }

    func testNumbersUseTheLocalesGrouping() throws {
        let screen = try draw(progress(.loading), locale: "de_DE")

        XCTAssertTrue(screen.labels.contains("1.240 of 2.000"), "\(screen.labels)")
    }

    func testNoCountShowsNoNumbers() throws {
        let screen = try draw(progress(.loading, total: nil, percent: nil))

        assertNoNumbers(screen)
        XCTAssertEqual(rows(screen.labels).count, 3)
        XCTAssertTrue(screen.values.contains("Loading"), "the bar with no count: \(screen.values)")
    }

    func testSlowText() throws {
        let screen = try draw(progress(.slow))

        XCTAssertTrue(screen.labels.contains("Taking longer than usual. Check that Acme Mac is awake."), "\(screen.labels)")
        XCTAssertFalse(screen.labels.contains(keepOpen), "one line at a time")
        XCTAssertTrue(screen.labels.contains("Linked to Acme Mac"))
        XCTAssertTrue(screen.labels.contains("62%"))
        XCTAssertTrue(screen.labels.contains("Open now"))
    }

    func testStoppedTexts() throws {
        for (offline, title) in [(true, "No internet connection"), (false, "Couldn't load your data")] {
            let screen = try draw(progress(.stopped(offline: offline)))

            for text in [title, "Loading stopped at 62%. It will go on from here.", "1,240 of 2,000", "Try again", "Open now"] {
                XCTAssertTrue(screen.labels.contains(text), "\(text): \(screen.labels)")
            }
            XCTAssertFalse(screen.labels.contains("Linked to Acme Mac"))
            XCTAssertFalse(screen.labels.contains(keepOpen))
            XCTAssertEqual(rows(screen.labels), [
                "Workbenches and sessions, loaded", "Inbox, waiting", "Calendar and recordings, waiting"
            ], "nothing spins while nothing runs")
        }
        let taps = Taps()
        let host = try hostContent(progress(.stopped(offline: true)), taps: taps)
        defer { host.close() }
        XCTAssertTrue(host.pump { WorkbenchHostedDemo.activate("Try again") })
        XCTAssertTrue(WorkbenchHostedDemo.activate("Open now"))
        XCTAssertEqual(taps.all, ["retry", "openNow"])
    }

    func testStoppedWithNoPercent() throws {
        let screen = try draw(progress(.stopped(offline: false), total: nil, percent: nil))

        XCTAssertTrue(screen.labels.contains("Loading stopped. It will go on from here."), "\(screen.labels)")
        assertNoNumbers(screen)
        XCTAssertFalse(screen.values.contains("Loading"), "no bar moves while nothing loads")
        XCTAssertTrue(screen.labels.contains("Try again"))
        XCTAssertTrue(screen.labels.contains("Open now"))
    }

    func testGap() async throws {
        let load = progress(.gap, rows: [.done, .empty, .missing])
        let screen = try draw(load)

        for text in [
            "Linked to Acme Mac", "Almost everything is here",
            "Calendar and recordings: not loaded yet. Acme Mac will keep trying.", "Open Inbox"
        ] {
            XCTAssertTrue(screen.labels.contains(text), "\(text): \(screen.labels)")
        }
        assertNoNumbers(screen)
        XCTAssertEqual(rows(screen.labels), [
            "Workbenches and sessions, loaded", "Inbox, nothing here yet", "Calendar and recordings, not loaded yet"
        ])
        XCTAssertFalse(screen.labels.contains("Open now"))

        // The screen stays until the owner's tap.
        let stage = try makeStage(load: load)
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open Inbox") }
        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac))
        XCTAssertTrue(WorkbenchHostedDemo.activate("Open Inbox"))
        try await stage.settle(host) { stage.root.linking.phase == .idle }
        XCTAssertNil(stage.session.firstLoad, "Open Inbox ends the load")
        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
    }

    /// Only a section with its data has the tick; one with none says so and has a neutral mark (spec, "Rows").
    func testTheMarkOfEveryRowState() {
        let load = progress(.gap, rows: [.done, .empty, .missing])
        let loading = progress(.loading, rows: [.done, .loading, .loading])
        let marks = load.rows.map { FirstLoadRowMark($0, in: load) } + loading.rows.map { FirstLoadRowMark($0, in: loading) }

        XCTAssertEqual(marks.map(\.symbol), [
            "checkmark.circle.fill", "minus.circle", "exclamationmark.circle", "checkmark.circle.fill", nil, "circle"
        ])
        XCTAssertEqual(marks.map(\.color), [
            PhoneTone.green.color, .secondary, PhoneTone.waitingForYou.color, PhoneTone.green.color, .secondary, .secondary
        ])
    }

    func testGapOutsideTheRows() throws {
        let screen = try draw(progress(.gap, rows: [.done, .done, .done]))

        XCTAssertTrue(screen.labels.contains("Some data is not loaded yet. Acme Mac will keep trying."), "\(screen.labels)")
        XCTAssertTrue(screen.labels.contains("Open Inbox"))
    }

    func testNoInboxRowUnderPolicyOff() async throws {
        var load = progress(.loading)
        load.rows.removeAll { $0.section == .inbox }
        XCTAssertEqual(rows(try draw(load).labels), ["Workbenches and sessions, loaded", "Calendar and recordings, loading"])

        let stage = try makeStage(load: load)
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }
        stage.session.firstLoad = nil
        try await stage.settle(host) { stage.root.linking.phase == .idle }
        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
    }

    /// The largest text on the smallest phone: the content scrolls, so its last button is still there.
    func testLargestTextScrolls() throws {
        let host = try hostContent(progress(.stopped(offline: true)), taps: Taps(), size: .accessibility5)
        defer { host.close() }
        XCTAssertTrue(host.pump { Self.scrollView(in: host.window) != nil }, "the content is in a scroll view")
        XCTAssertTrue(HostedStack.accessibilityLabels(in: host.window).contains("Open now"))
    }

    /// The mark stands centred in a column of a fixed width: at the largest text it must not reach the row's title.
    func testLargestTextKeepsTheMarkOffTheTitle() {
        for mark in [FirstLoadRowMark.current, .waiting, .done, .empty, .missing] {
            let icon = UIHostingController(rootView: FirstLoadMarkIcon(mark: mark).dynamicTypeSize(.accessibility5))
            let width = icon.sizeThatFits(in: CGSize(width: 1_000, height: 1_000)).width
            XCTAssertGreaterThan(width, 0)
            XCTAssertLessThan((width - PhoneMetrics.stepColumn) / 2, Spacing.medium, "\(mark): \(width) pt wide")
        }
    }

    // MARK: - Closing

    func testEndOpensTheInbox() async throws {
        let stage = try makeStage(load: progress(.loading))
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("62%") }

        stage.session.firstLoad = nil
        try await stage.settle(host) { stage.root.linking.phase == .idle }

        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
        XCTAssertFalse(stage.clock.hasSleeper(within: .seconds(60)), "no pause after a load")
    }

    /// After a restart a gap shows as loading until the launch fetch ends: the screen goes on through the change.
    func testAChangeOfPhaseKeepsTheScreen() async throws {
        let stage = try makeStage(load: progress(.loading))
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }

        stage.session.firstLoad = progress(.gap, rows: [.done, .done, .missing])
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open Inbox") }

        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac))
    }

    /// Open now closes the screen and keeps the load, with its flag in the mark.
    func testOpenNowKeepsTheLoad() async throws {
        let stage = try makeStage(load: progress(.loading))
        // A pending mark no fetch of this session ends.
        try stage.session.store.beginFirstLoad(link: "nonce-1")
        stage.session.firstLoadTracker = FirstLoadTracker(link: "nonce-1", markSerial: .max)
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { WorkbenchHostedDemo.activate("Open now") }

        try await stage.settle(host) { stage.root.linking.phase == .idle }

        XCTAssertEqual(try stage.session.store.firstLoadMark()?.openedEarly, true)
        XCTAssertEqual(stage.session.firstLoad?.openedEarly, true, "the load goes on")
        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
    }

    /// A link finishes between the tap and the close: the screen up now is the new tower's. The late close neither takes
    /// it down nor asks for notifications; the new screen asks when it comes up and again when it closes.
    func testALateCloseLeavesAnotherTowersScreen() async throws {
        let bench = try await LinkBench.linked(self)
        let (model, linkHost) = (bench.model, bench.host)
        let stage = try makeStage(load: progress(.loading))
        model.dismiss()
        model.showFirstLoad(hubID: stage.session.hubID, macName: "Home Mac")
        let old = HostedStack(stage.view(hubID: stage.session.hubID), env: stage.root.env, linking: model)
        try await settle(old) { HostedStack.accessibilityLabels(in: old.window).contains("Open now") }
        await model.open(try bench.url())
        XCTAssertEqual(model.linkedHubID, hubID, "the other tower's link is done")

        XCTAssertTrue(WorkbenchHostedDemo.activate("Open now"))
        await turnAWhile(old)
        old.close()

        XCTAssertEqual(model.phase, .linked(macName: mac))
        XCTAssertEqual(model.linkedHubID, hubID)
        XCTAssertEqual(linkHost.openedInbox, 0)
        XCTAssertEqual(linkHost.permissionRequests, 0)

        // No session of the new tower here, so its screen closes at once.
        let new = HostedStack(stage.view(hubID: hubID), env: stage.root.env, linking: model)
        defer { new.close() }
        try await settle(new) { linkHost.permissionRequests == 2 }
        XCTAssertEqual(model.phase, .idle)
        XCTAssertEqual(linkHost.openedInbox, 1)
    }

    /// Also the mark that could not be written: never a stuck screen.
    func testNothingToLoadWaitsOneSecond() async throws {
        let stage = try makeStage(load: nil)
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { stage.clock.hasSleeper(within: .seconds(1)) }
        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac))
        let labels = HostedStack.accessibilityLabels(in: host.window)
        XCTAssertTrue(labels.contains("Linked to Acme Mac"), "\(labels)")
        XCTAssertFalse(labels.contains("Open now"))

        stage.clock.advance(by: .milliseconds(999))
        for _ in 0..<50 { await Task.yield() }
        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac), "not before the second is over")

        stage.clock.advance(by: .milliseconds(1))
        try await stage.settle(host) { stage.root.linking.phase == .idle }
        try await stage.settle(host) { stage.root.env.navigation.tab == .inbox }
    }

    /// The load appears during that second, and the sleep ends all the same: the screen stays, for the load.
    func testALoadAppearingDuringTheSecondKeepsTheScreen() async throws {
        let stage = try makeStage(load: nil)
        let gate = Gate()
        let host = stage.host { _ in await gate.wait() }
        defer { host.close() }
        try await stage.settle(host) { gate.isWaiting }

        stage.session.firstLoad = progress(.loading)
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }
        gate.open()
        await turnAWhile(host)

        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac))
        stage.session.firstLoad = nil
        try await stage.settle(host) { stage.root.linking.phase == .idle }
    }

    /// Try again starts one fetch of the tower on screen.
    func testTryAgainFetches() async throws {
        let stage = try makeStage(load: nil)
        // The session's own first fetches are over: one that runs would take the tap's place.
        await stage.session.waitForBoot()
        _ = await stage.session.runningFetch?.task.value
        stage.session.firstLoad = progress(.stopped(offline: false))
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Try again") }
        XCTAssertNil(stage.session.runningFetch)
        let before = stage.session.fetchSerial

        XCTAssertTrue(WorkbenchHostedDemo.activate("Try again"))
        await turnAWhile(host)

        XCTAssertEqual(stage.session.fetchSerial, before + 1, "one fetch")
        XCTAssertEqual(stage.root.linking.phase, .linked(macName: mac), "the screen stays")
    }

    /// The Mac removed this phone while the screen was open: the mark goes, and the screen with it.
    func testUnlinkClosesTheScreen() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }
        let session = try XCTUnwrap(root.env.session(hubID))
        await root.launch { [] }.value
        XCTAssertEqual(root.linking.phase, .linked(macName: mac))
        let host = HostedStack(FirstLoadView(macName: mac, hubID: hubID), env: root.env, linking: root.linking)
        defer { host.close() }
        try await settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }

        await root.markRemovedByMac(hubID)
        try await settle(host) { root.linking.phase == .idle }

        XCTAssertNil(try session.store.firstLoadMark())
    }

    /// The tower itself went away (the account check): no session is left to say that the load ended.
    func testARemovedTowerClosesTheScreen() async throws {
        let stage = try makeStage(load: progress(.loading))
        let host = stage.host()
        defer { host.close() }
        try await stage.settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }

        stage.root.env.remove(stage.session.hubID)

        try await stage.settle(host) { stage.root.linking.phase == .idle }
    }

    // MARK: - The prompt

    func testPromptComesFirstAndOnce() async throws {
        let bench = try await LinkBench.linked(self)
        let (model, linkHost) = (bench.model, bench.host)
        XCTAssertEqual(model.phase, .linked(macName: mac))
        XCTAssertEqual(model.linkedHubID, hubID)
        XCTAssertEqual(linkHost.permissionRequests, 0, "not before the screen is there")

        let stage = try makeStage(load: progress(.loading, received: 0, percent: 0))
        let first = HostedStack(stage.view(hubID: stage.session.hubID), env: stage.root.env, linking: model)
        try await settle(first) { linkHost.permissionRequests == 1 }
        XCTAssertEqual(model.phase, .linked(macName: mac), "asked while the load is at 0")
        first.close()

        // The same link drawn again asks nothing.
        let second = HostedStack(stage.view(hubID: stage.session.hubID), env: stage.root.env, linking: model)
        try await settle(second) { HostedStack.accessibilityLabels(in: second.window).contains("Open now") }
        second.close()
        XCTAssertEqual(linkHost.permissionRequests, 1)

        // Reopened from the strip or after a restart: not asked.
        model.dismiss()
        model.showFirstLoad(hubID: hubID, macName: mac)
        let third = HostedStack(stage.view(hubID: stage.session.hubID), env: stage.root.env, linking: model)
        defer { third.close() }
        try await settle(third) { HostedStack.accessibilityLabels(in: third.window).contains("Open now") }
        XCTAssertEqual(model.phase, .linked(macName: mac))
        XCTAssertEqual(linkHost.permissionRequests, 1)
    }

    /// A scan of a tower already linked names its hub too, for the screen.
    func testARescanNamesItsHub() async throws {
        let bench = try await LinkBench.linked(self)
        // The app started again: nothing left of the first link's screen.
        let model = bench.makeModel()
        XCTAssertNil(model.linkedHubID)

        await model.open(try bench.url())

        XCTAssertEqual(model.phase, .linked(macName: mac))
        XCTAssertEqual(model.linkedHubID, hubID)
        XCTAssertEqual(bench.host.linkedCalls.count, 1, "already linked: not linked again")
    }

    // MARK: - Launch

    func testLaunchBringsTheScreenBack() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }

        await root.launch { [] }.value

        XCTAssertEqual(root.linking.phase, .linked(macName: mac))
        XCTAssertEqual(root.linking.linkedHubID, hubID)
        XCTAssertEqual(root.env.session(hubID)?.firstLoad?.openedEarly, false)
    }

    func testLaunchAfterOpenNowDoesNot() async throws {
        let root = try liveRoot {
            try $0.store.beginFirstLoad(link: "nonce-1")
            try $0.store.noteFirstLoadOpenedEarly(link: "nonce-1")
        }

        await root.launch { [] }.value

        XCTAssertEqual(root.linking.phase, .idle)
        XCTAssertNotNil(root.env.session(hubID)?.firstLoad, "still pending, for the strip")
    }

    func testLaunchWithNoMarkShowsNothing() async throws {
        let root = try liveRoot { _ in }

        await root.launch { [] }.value

        XCTAssertEqual(root.linking.phase, .idle)
    }

    /// A scan already on screen at launch (the app opened by a link) wins.
    func testAScanInProgressWinsAtLaunch() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }
        root.linking.startScan()

        await root.launch { [] }.value

        XCTAssertEqual(root.linking.phase, .scanning)
        XCTAssertNil(root.linking.linkedHubID)
    }

    // MARK: - A Relay link that finishes later

    /// The link was confirmed, the app went away before it finished: the return to the foreground finishes it.
    func testAForegroundResumeShowsTheScreen() async throws {
        let root = try liveRoot(finishing: [Finishing(hubID, mac)])
        var prompts = 0
        root.promptForNotifications = { prompts += 1 }

        await root.becameActive().value

        XCTAssertEqual(root.linking.phase, .linked(macName: mac))
        XCTAssertEqual(root.linking.linkedHubID, hubID)
        XCTAssertNotNil(root.env.session(hubID))
        for _ in 0..<2 { await root.linking.askForNotifications() }
        XCTAssertEqual(prompts, 1, "asked once, as after a link on the link screen")
    }

    func testTryAgainOnAFinishingLinkShowsTheScreen() async throws {
        let root = try liveRoot(finishing: [Finishing(hubID, mac, .needsOwner(.tooManyMacs), inSlots: true)])
        await root.becameActive().value
        XCTAssertEqual(root.linking.phase, .idle, "it waits for the owner")

        await root.linking.tryAgain(hubID)

        XCTAssertEqual(root.linking.phase, .linked(macName: mac))
        XCTAssertEqual(root.linking.linkedHubID, hubID)
    }

    /// A finish that comes while the owner scans another code leaves the scanner up; the load waits.
    func testAFinishDuringAScanLeavesTheScanner() async throws {
        let root = try liveRoot(finishing: [Finishing(hubID, mac)])
        root.linking.startScan()

        await root.becameActive().value

        XCTAssertTrue(root.linking.promotedLinks.isEmpty, "it finished")
        XCTAssertEqual(root.linking.phase, .scanning)
        XCTAssertNil(root.linking.linkedHubID)
        XCTAssertEqual(root.env.session(hubID)?.firstLoad?.openedEarly, false, "pending, for the strip")
    }

    /// Two links in one resume: the screen is of the newly linked tower, the one on screen behind it.
    func testTheNewlyLinkedOfTwoFinishedLinksGetsTheScreen() async throws {
        let root = try liveRoot(finishing: [Finishing(hubID, mac), Finishing(TestHub.home, "Home Mac")])

        await root.becameActive().value

        XCTAssertEqual(Set(root.linking.links.map(\.hubID)), [hubID, TestHub.home], "both finished")
        XCTAssertEqual(root.linking.phase, .linked(macName: "Home Mac"))
        XCTAssertEqual(root.linking.linkedHubID, TestHub.home)
        XCTAssertEqual(root.env.activeHubID, TestHub.home)
        XCTAssertEqual(root.env.session(hubID)?.firstLoad?.openedEarly, false, "the first one's load is still pending")
    }

    /// A restored screen gives way to a link that finishes later, and Open now is then about the new tower only.
    func testALateLinkReplacesARestoredScreen() async throws {
        let root = try liveRoot(linked: [(hubID, mac)], finishing: [Finishing(TestHub.home, "Home Mac")]) {
            try $0.store.beginFirstLoad(link: "nonce-1")
        }
        let launch = root.launch { [] }
        XCTAssertEqual(root.linking.phase, .linked(macName: mac), "restored")

        await launch.value

        XCTAssertEqual(root.linking.phase, .linked(macName: "Home Mac"))
        XCTAssertEqual(root.linking.linkedHubID, TestHub.home)
        root.env.navigation.tab = .chats
        let host = HostedStack(AppRootView(root: root), env: root.env, linking: root.linking)
        defer { host.close() }
        try await settle(host) { WorkbenchHostedDemo.labels().contains("Linked to Home Mac") }

        XCTAssertTrue(WorkbenchHostedDemo.activate("Open now"))
        try await settle(host) { root.linking.phase == .idle }
        await turnAWhile(host)

        XCTAssertEqual(root.env.session(TestHub.home)?.firstLoad?.openedEarly, true)
        XCTAssertEqual(root.env.session(hubID)?.firstLoad?.openedEarly, false, "neither opened early nor ended")
        XCTAssertEqual(root.env.activeHubID, TestHub.home)
        XCTAssertEqual(root.env.navigation.tab, .inbox)
    }

    /// Settings → Towers is pushed on a tab: the screen comes up over it.
    func testTryAgainInSettingsBringsTheScreenUp() async throws {
        let root = try liveRoot(
            linked: [(TestHub.home, "Home Mac")], finishing: [Finishing(hubID, mac, .needsOwner(.tooManyMacs), inSlots: true)]
        )
        root.linking.refreshLinks()
        root.env.navigation.showTowerSettings(hubID: TestHub.home, detail: false)
        let host = HostedStack(AppRootView(root: root), env: root.env, linking: root.linking)
        defer { host.close() }
        try await settle(host) { WorkbenchHostedDemo.labels().contains("Try Again") }

        XCTAssertTrue(WorkbenchHostedDemo.activate("Try Again"))

        try await settle(host) { root.linking.phase == .linked(macName: mac) }
        try await settle(host) { WorkbenchHostedDemo.labels().contains("Linked to Acme Mac") }
    }

    /// The slots screen is a sheet over Settings, and a removal there makes the same attempt: the new link's hub comes
    /// on screen, which takes the sheet away, and the screen comes up.
    func testAFinishUnderTheSlotsSheetBringsTheScreenUp() async throws {
        let root = try liveRoot(
            linked: [(TestHub.home, "Home Mac")], finishing: [Finishing(hubID, mac, .needsOwner(.slotsFull), inSlots: true)]
        )
        root.linking.refreshLinks()
        root.env.navigation.showTowerSettings(hubID: TestHub.home, detail: false)
        let host = HostedStack(AppRootView(root: root), env: root.env, linking: root.linking)
        defer { host.close() }
        try await settle(host) { WorkbenchHostedDemo.activate("Manage towers") }
        try await settle(host) { host.window.rootViewController?.presentedViewController != nil }

        await root.linking.tryAgain(hubID)

        XCTAssertEqual(root.linking.phase, .linked(macName: mac))
        try await settle(host) { WorkbenchHostedDemo.labels().contains("Linked to Acme Mac") }
    }

    // MARK: - A tapped alert

    /// The tap that launched the app comes right after the launch brought the screen back: its session opens.
    func testATapAtLaunchWinsOverARestoredLoad() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }
        let launch = root.launch { [] }
        XCTAssertEqual(root.linking.phase, .linked(macName: mac))

        root.open(.session(hubID: hubID, sessionID: 11))
        await launch.value

        XCTAssertEqual(root.linking.phase, .idle)
        XCTAssertEqual(root.env.navigation.tab, .workbench)
        XCTAssertEqual(root.env.navigation.workbenchPath.count, 1)
        XCTAssertEqual(root.env.session(hubID)?.firstLoad?.openedEarly, true, "the load goes on, for the strip")
    }

    /// An alert of another tower: the screen's own tower is the one opened early, and the tab stays the alert's.
    func testATapWhileTheScreenIsUpWins() async throws {
        let root = try liveRoot(linked: [(hubID, mac), (TestHub.home, "Home Mac")]) { try $0.store.beginFirstLoad(link: "nonce-1") }
        await root.launch { [] }.value
        XCTAssertEqual(root.linking.phase, .linked(macName: mac))
        let host = HostedStack(FirstLoadView(macName: mac, hubID: hubID), env: root.env, linking: root.linking)
        defer { host.close() }
        try await settle(host) { HostedStack.accessibilityLabels(in: host.window).contains("Open now") }

        root.open(.ask(hubID: TestHub.home, askID: 3))
        await turnAWhile(host)

        XCTAssertEqual(root.linking.phase, .idle)
        XCTAssertEqual(root.env.activeHubID, TestHub.home)
        XCTAssertEqual(root.env.navigation.tab, .workbench, "not the Inbox")
        XCTAssertEqual(root.env.navigation.workbenchPath.count, 1)
        XCTAssertEqual(root.env.session(hubID)?.firstLoad?.openedEarly, true)
    }

    /// The screen closed and iOS still asks about notifications: an alert tapped then keeps its screen.
    func testATapDuringThePermissionRequestWins() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }
        await root.launch { [] }.value
        let gate = Gate()
        root.promptForNotifications = { await gate.wait() }
        let finish = Task { await root.linking.finish() }
        for _ in 0..<1_000 where !gate.isWaiting { await Task.yield() }
        XCTAssertTrue(gate.isWaiting, "the request is open")

        root.open(.session(hubID: hubID, sessionID: 11))
        gate.open()
        await finish.value

        XCTAssertEqual(root.env.navigation.tab, .workbench, "not the Inbox")
        XCTAssertEqual(root.env.navigation.workbenchPath.count, 1)
    }

    func testATapForAMissingTowerLeavesTheScreen() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }
        await root.launch { [] }.value
        let tab = root.env.navigation.tab

        root.open(.ask(hubID: TestHub.gone, askID: 3))

        XCTAssertEqual(root.linking.phase, .linked(macName: mac))
        XCTAssertEqual(root.env.navigation.tab, tab)
        XCTAssertEqual(root.env.session(hubID)?.firstLoad?.openedEarly, false)
    }

    /// Only the first-load screen gives way: a scan stays over the alert's screen.
    func testATapDuringAScanLeavesTheScanner() async throws {
        let root = try liveRoot { try $0.store.beginFirstLoad(link: "nonce-1") }
        root.linking.startScan()

        root.open(.session(hubID: hubID, sessionID: 11))

        XCTAssertEqual(root.linking.phase, .scanning)
        XCTAssertEqual(root.env.navigation.tab, .workbench)
        XCTAssertNotEqual(root.env.session(hubID)?.firstLoad?.openedEarly, true)
    }

    // MARK: - Auto-lock

    func testIdleTimer() async throws {
        let stage = try makeStage(load: progress(.loading))
        let host = stage.host()
        defer { host.close() }
        let timer = stage.idleTimer
        try await stage.settle(host) { timer.isIdleTimerDisabled }

        stage.session.firstLoad = progress(.stopped(offline: true))
        try await stage.settle(host) { !timer.isIdleTimerDisabled }
        stage.session.firstLoad = progress(.slow)
        try await stage.settle(host) { timer.isIdleTimerDisabled }
        stage.session.firstLoad = progress(.gap, rows: [.done, .done, .missing])
        try await stage.settle(host) { !timer.isIdleTimerDisabled }

        stage.session.firstLoad = progress(.loading)
        try await stage.settle(host) { timer.isIdleTimerDisabled }
        stage.scene.phase = .inactive
        try await stage.settle(host) { !timer.isIdleTimerDisabled }
        stage.scene.phase = .active
        try await stage.settle(host) { timer.isIdleTimerDisabled }
        stage.scene.shown = false
        try await stage.settle(host) { !timer.isIdleTimerDisabled }
    }
}

// MARK: - Helpers

extension FirstLoadViewTests {
    /// What the content's buttons called, in order.
    @MainActor
    final class Taps {
        var all: [String] = []
    }

    final class FakeIdleTimer: IdleTimerControlling {
        var isIdleTimerDisabled = false
    }

    /// A sleep that ends when the test says so, and not when its task is cancelled.
    @MainActor
    final class Gate {
        private var waiter: CheckedContinuation<Void, Never>?
        var isWaiting: Bool { waiter != nil }

        func wait() async {
            await withCheckedContinuation { waiter = $0 }
        }

        func open() {
            waiter?.resume()
            waiter = nil
        }
    }

    /// A confirmed Relay link an earlier run left unfinished.
    private struct Finishing {
        let hubID: String
        let macName: String
        let state: PromotedLink.State
        /// The relay already holds the tower, so the owner's Try Again only finishes the link.
        let inSlots: Bool

        init(_ hubID: String, _ macName: String, _ state: PromotedLink.State = .promoted, inSlots: Bool = false) {
            (self.hubID, self.macName, self.state, self.inSlots) = (hubID, macName, state, inSlots)
        }
    }

    /// The scene around the hosted screen: its phase, and whether the screen is there.
    @MainActor
    @Observable
    final class Scene {
        var phase: ScenePhase = .active
        var shown = true
    }

    private struct SceneView: View {
        let scene: Scene
        let content: FirstLoadView

        var body: some View {
            Group {
                if scene.shown { content }
            }
            .environment(\.scenePhase, scene.phase)
        }
    }

    /// A demo root whose link screen is up for its one tower, with a load the test sets by hand: the session holds no
    /// mark, so its own look at the store changes nothing.
    @MainActor
    struct Stage {
        let root: AppRoot
        let session: HubSession
        let clock = ManualTestClock()
        let idleTimer = FakeIdleTimer()
        let scene = Scene()

        func view(hubID: String, sleep: (@Sendable (Duration) async throws -> Void)? = nil) -> FirstLoadView {
            let clock = clock
            return FirstLoadView(
                macName: "Acme Mac", hubID: hubID, sleep: sleep ?? { try await clock.sleep(until: clock.now.advanced(by: $0)) },
                idleTimer: idleTimer
            )
        }

        func host(sleep: (@Sendable (Duration) async throws -> Void)? = nil) -> HostedStack {
            HostedStack(SceneView(scene: scene, content: view(hubID: session.hubID, sleep: sleep)), env: root.env, linking: root.linking)
        }

        func settle(_ host: HostedStack, _ condition: () -> Bool) async throws {
            try await FirstLoadViewTests.turn(host, condition)
        }
    }

    private func makeStage(load: FirstLoadProgress?) throws -> Stage {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let session = try HubSession(
            transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo,
            hubID: DemoSeed.primary.hubID, defaults: defaults, recordingsDirectory: try makeRecordingsDirectory()
        )
        addTeardownBlock { @MainActor in session.stop() }
        env.add(session)
        env.activate(session.hubID)
        env.navigation.tab = .chats
        let root = try AppRoot.demo(env, defaults: defaults)
        root.promptForNotifications = {}
        session.firstLoad = load
        root.linking.showFirstLoad(hubID: session.hubID, macName: mac)
        return Stage(root: root, session: session)
    }

    private func settle(_ host: HostedStack, _ condition: () -> Bool) async throws {
        try await Self.turn(host, condition)
    }

    /// Turns enough for whatever was started to end, for a test that nothing more happens.
    private func turnAWhile(_ host: HostedStack) async {
        for _ in 0..<20 {
            _ = host.pump { false }
            await Task.yield()
        }
    }

    /// Turns the run loop and yields, so SwiftUI's own tasks and the test's both run, until `condition` holds.
    private static func turn(_ host: HostedStack, _ condition: () -> Bool) async throws {
        try await host.settle(condition)
    }

    private func progress(
        _ phase: FirstLoadPhase,
        received: Int = 1_240,
        total: Int? = 2_000,
        percent: Int? = 62,
        rows: [FirstLoadRowState] = [.done, .loading, .loading]
    ) -> FirstLoadProgress {
        .sample(phase, received: received, total: total, percent: percent, rows: rows)
    }

    private func hostContent(
        _ load: FirstLoadProgress?, taps: Taps, locale: String = "en_US", size: DynamicTypeSize = .large
    ) throws -> HostedStack {
        let root = try makeStage(load: nil).root
        let content = FirstLoadContent(
            macName: mac, progress: load,
            retry: { taps.all.append("retry") }, openNow: { taps.all.append("openNow") }, openInbox: { taps.all.append("openInbox") }
        )
        return HostedStack(
            content.environment(\.locale, Locale(identifier: locale)).dynamicTypeSize(size), env: root.env, linking: root.linking
        )
    }

    /// The content's accessibility labels and values.
    private func draw(_ load: FirstLoadProgress?, locale: String = "en_US") throws -> (labels: [String], values: [String]) {
        let host = try hostContent(load, taps: Taps(), locale: locale)
        defer { host.close() }
        XCTAssertTrue(host.pump { rows(HostedStack.accessibilityLabels(in: host.window)).count == load?.rows.count })
        return (HostedStack.accessibilityLabels(in: host.window), HostedStack.accessibilityValues(in: host.window))
    }

    private func rows(_ labels: [String]) -> [String] {
        labels.filter { label in FirstLoadSection.allCases.contains { label.hasPrefix($0.title + ", ") } }
    }

    private func assertNoNumbers(_ screen: (labels: [String], values: [String]), line: UInt = #line) {
        let all = screen.labels + screen.values
        XCTAssertFalse(all.contains { $0.contains("%") || $0.contains(" of ") }, "\(all)", line: line)
    }

    private static func scrollView(in view: UIView) -> UIScrollView? {
        (view as? UIScrollView) ?? view.subviews.lazy.compactMap { scrollView(in: $0) }.first
    }

    /// A live root with one linked tower; `before` runs on an earlier session over the same replica, as the run of the
    /// app before this launch.
    private func liveRoot(before: (HubSession) throws -> Void) throws -> AppRoot {
        try liveRoot(linked: [(hubID, mac)], before: before)
    }

    /// A live root with the `linked` towers and the Relay links still `finishing`, the oldest first. `before` runs for
    /// `hubID`, which is the active one, when it is linked.
    private func liveRoot(
        linked: [(id: String, name: String)] = [], finishing: [Finishing] = [], before: (HubSession) throws -> Void = { _ in }
    ) throws -> AppRoot {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent("first-load-\(UUID().uuidString)", isDirectory: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        let paths = HubPaths(
            groupDirectory: base.appendingPathComponent("group", isDirectory: true),
            localDirectory: base.appendingPathComponent("local", isDirectory: true),
            recordingsBase: base.appendingPathComponent("phone-recordings", isDirectory: true)
        )
        for directory in [paths.groupDirectory, paths.localDirectory, paths.recordingsBase] {
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        }
        let keyStore = try TestE2E.phoneStore()
        let defaults = try makeDefaults()
        let registry = try HubRegistry(path: paths.registryPath)
        for (id, name) in linked {
            try registry.upsert(record(id, name), now: Date())
        }
        let identity = DeviceIdentity(deviceID: try keyStore.deviceID()?.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0")
        let factory = HubSessionFactory { [weak self] _, hubID, route, device in
            try paths.prepare(hubID)
            let session = try HubSession(
                transport: InMemoryCloudTransport(), replicaPath: paths.replicaPath(hubID), backend: .live, hubID: hubID,
                linkedDevice: device, keys: TestHub.keys(hubID, store: keyStore), defaults: defaults,
                recordingsDirectory: paths.recordingsDirectory(hubID), hold: RecordingHold(directory: paths.holdDirectory), route: route
            )
            self?.addTeardownBlock { @MainActor [weak session] in
                await session?.shutDown()
                session?.closeDatabases()
            }
            return session
        }
        if let row = try registry.row(hubID) {
            let earlier = try factory.make(nil, hubID, .cloudKit(.private), identity.linkedDevice(for: row.link))
            earlier.stop()
            try before(earlier)
            try registry.setActive(hubID)
        }
        let relay = FakeRelayOps(clock: FakeLinkClock(now: Date(timeIntervalSince1970: 1_800_000_000)))
        try seed(finishing, in: LinkStore(defaults: defaults), relay: relay)
        let env = try AppEnvironment.live(registry: registry, paths: paths, factory: factory, identity: identity, defaults: defaults) { _ in }
        let root = AppRoot(
            env: env, registry: registry, paths: paths, factory: factory, identity: identity, defaults: defaults,
            linking: LinkingViewModel(
                access: FakeLinkAccess(log: LinkEventLog()), store: LinkStore(defaults: defaults), identity: identity, keys: keyStore,
                clock: SystemLinkClock(), relay: relay
            ),
            startWork: nil,
            farewellDelivery: AppRoot.FarewellDelivery(isPending: { _, _ in false }, pause: .milliseconds(20))
        )
        root.promptForNotifications = {}
        return root
    }

    private func record(_ hubID: String, _ macName: String, nonce: String = "nonce-1") -> LinkRecord {
        LinkRecord(
            hubID: hubID, macName: macName, scope: .private, ownerName: "_owner-acme", userRecordName: "_owner-acme",
            nonce: nonce, dataShareURL: nil, relayShareURL: nil, deviceID: TestPhone.deviceID(),
            linkedAt: Date(timeIntervalSince1970: 1_800_000_000)
        )
    }

    private func seed(_ finishing: [Finishing], in store: LinkStore, relay: FakeRelayOps) throws {
        var promoted: [String: PromotedLink] = [:]
        for (index, item) in finishing.enumerated() {
            let relayMac = RelayTestMac(seed: UInt8(7 + index))
            var link = record(item.hubID, item.macName, nonce: "nonce-r\(index)")
            link.relayAuthPub = relayMac.authPubText
            link.setRelay(mac: relayMac.deviceID)
            let since = Date(timeIntervalSince1970: 1_800_000_000 + Double(index))
            promoted[item.hubID] = PromotedLink(
                link: link, slot: "slot-\(index)", slotExpiresAt: since.addingTimeInterval(600), state: item.state, since: since, vouchedAt: nil
            )
            if item.inSlots { relay.slots.append(relayMac.deviceID) }
        }
        store.promoted = promoted
    }
}

extension FirstLoadProgress {
    /// The mockup's load; the screenshot tour draws it too.
    static func sample(
        _ phase: FirstLoadPhase,
        received: Int = 1_240,
        total: Int? = 2_000,
        percent: Int? = 62,
        rows: [FirstLoadRowState] = [.done, .loading, .loading]
    ) -> Self {
        Self(
            phase: phase, received: received, total: total, percent: percent,
            rows: zip(FirstLoadSection.allCases, rows).map { FirstLoadRow(section: $0, state: $1) }, openedEarly: false
        )
    }
}

extension FirstLoadContent {
    /// The screen for a picture: its buttons do nothing.
    static func sample(_ macName: String, _ progress: FirstLoadProgress = .sample(.loading)) -> Self {
        Self(macName: macName, progress: progress, retry: {}, openNow: {}, openInbox: {})
    }
}

/// A link flow with fakes that linked `TestHub.acme` over iCloud: its phase is `.linked`.
@MainActor
private struct LinkBench {
    let model: LinkingViewModel
    let host: FakeLinkHost
    /// Another run of the app: a new model over the same link.
    let makeModel: () -> LinkingViewModel
    private let payload: LinkPayload

    /// The same code scanned again.
    func url() throws -> URL { try payload.url() }

    static func linked(_ test: XCTestCase) async throws -> Self {
        let keyStore = try TestE2E.phoneStore()
        let clock = FakeLinkClock(now: Date(timeIntervalSince1970: 1_800_000_000))
        let log = LinkEventLog()
        let access = FakeLinkAccess(log: log)
        access.userRecordNameValue = "_owner-acme"
        let host = FakeLinkHost(log: log)
        host.keys = keyStore
        let identity = DeviceIdentity(
            deviceID: try keyStore.deviceID()?.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0"
        )
        let issued = Int64(clock.now().timeIntervalSince1970) - 10
        let payload = LinkPayload(
            v: LinkPayload.currentVersion, hubID: TestHub.acme, macName: "Acme Mac", ownerUser: "_owner-acme",
            nonce: LinkPayload.makeNonce(), iat: issued, exp: issued + LinkPayload.lifetime, dataShare: nil, relayShare: nil,
            hubSigningKey: WireBytes.base64URL(TestE2E.hubSigningKey.publicKey.rawRepresentation),
            hubAgreementKey: WireBytes.base64URL(TestE2E.hubAgreementKey.publicKey.rawRepresentation)
        )
        host.mac = { writes in
            guard writes.contains(where: { $0.linkNonce == payload.nonce }) else { return nil }
            return DeviceGrant(
                deviceID: identity.deviceID ?? "", hubID: payload.hubID, name: identity.name, scope: .private, linked: true,
                linkRefused: nil, linkedAt: clock.now(), typingAllowed: false, startSessionsAllowed: true, decidedAt: clock.now()
            )
        }
        let defaults = try test.makeDefaults()
        let makeModel = {
            let model = LinkingViewModel(
                access: access, store: LinkStore(defaults: defaults), identity: identity, keys: keyStore, clock: clock
            )
            model.host = host
            return model
        }
        let model = makeModel()
        await model.open(try payload.url())
        return Self(model: model, host: host, makeModel: makeModel, payload: payload)
    }
}
