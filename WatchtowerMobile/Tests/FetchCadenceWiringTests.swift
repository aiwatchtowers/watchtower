import SwiftUI
import UIKit
import WatchtowerHostedRelay
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The phone fetches when something changed (board #724, owner decision
/// Q1): a 60 s safety poll on every tab that pauses whenever the app is not
/// active, a return to the foreground that fetches unless the last fetch is
/// seconds old (then only a local apply), pushes fetched at once with the
/// light depth (the zone poll only on a foreground push's fallback), and
/// one follow-up for pushes that land during a fetch. The sleeper, the clock
/// and the CloudKit reach are all stepped by hand: no wall-clock wait
/// decides anything.
@MainActor
final class FetchCadenceWiringTests: XCTestCase {
    private struct Wired {
        let env: HubSession
        let sleeper: TickSleeper
        let clock: MutableClock
        let remote: RemoteFetchRecorder
        let counter: EnergyCounter
        /// The demo hub's records, and the defaults holding its seq ceiling, for a later save in the hub's name.
        let transport: InMemoryCloudTransport
        let defaults: UserDefaults
    }

    /// A booted demo environment whose safety poll waits on its first sleep.
    /// `wake` stands in for the live transport's wake, answering `verdict`.
    private func makeWired(
        verdict: RelayWakeVerdict? = nil, wake: (@Sendable () async -> Void)? = nil
    ) async throws -> Wired {
        let sleeper = TickSleeper()
        let clock = MutableClock()
        let remote = RemoteFetchRecorder()
        let counter = EnergyCounter(defaults: try makeDefaults())
        let transport = InMemoryCloudTransport()
        let defaults = try makeDefaults()
        let env = try HubSession(
            transport: transport,
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            defaults: defaults,
            recordingsDirectory: try makeRecordingsDirectory(),
            now: { clock.now },
            remoteReach: { try await remote.reaching($0) },
            wake: wake.map { wake in { await wake(); return verdict } },
            sleep: { try await sleeper.sleep($0) },
            energy: counter
        )
        addTeardownBlock { @MainActor in env.stop() }
        try await poll({ env.isLooping && sleeper.waitingCount == 1 }, "the boot did not start the safety poll")
        return Wired(
            env: env, sleeper: sleeper, clock: clock, remote: remote, counter: counter, transport: transport, defaults: defaults
        )
    }

    // MARK: - Safety poll

    func testTheSafetyPollRunsEveryMinuteOnEveryTab() async throws {
        let wired = try await makeWired()
        XCTAssertEqual(SessionCadence.safetyPollInterval, .seconds(60))
        XCTAssertEqual(wired.sleeper.requested, [.seconds(60)])
        XCTAssertEqual(wired.remote.depths, [.full], "the launch fetch only: no poll right behind it")

        let app = AppEnvironment.single(wired.env, defaults: try makeDefaults())
        for tab in RootTabView.Tab.allCases {
            app.navigation.tab = tab
        }
        wired.sleeper.tick()
        try await poll({ wired.remote.depths.count == 2 && wired.sleeper.waitingCount == 1 }, "a tick is one fetch")
        XCTAssertEqual(wired.remote.depths, [.full, .full], "the safety poll keeps the zone poll's guarantee")
        XCTAssertEqual(wired.sleeper.requested, [.seconds(60), .seconds(60)], "the tab sets no cadence")
        XCTAssertEqual(wired.counter.counts(daysAgo: 0)[.fetchLoop], 1)
    }

    func testInactiveAndBackgroundPauseThePoll() async throws {
        let wired = try await makeWired()
        XCTAssertFalse(RootTabView.isActive(in: .inactive))
        XCTAssertFalse(RootTabView.isActive(in: .background))

        for phase in [ScenePhase.inactive, .background] {
            wired.env.setActive(RootTabView.isActive(in: phase))
            XCTAssertFalse(wired.env.isLooping)
            try await poll({ wired.sleeper.waitingCount == 0 }, "the paused poll's sleep is cancelled")
            let fetched = wired.remote.depths.count
            wired.sleeper.tick()
            await Task.yield()
            XCTAssertEqual(wired.remote.depths.count, fetched, "no fetch while \(phase)")
            wired.env.setActive(true)
            try await poll { wired.sleeper.waitingCount == 1 }
        }
    }

    /// The Inbox root's one pull-to-refresh (three tabs spec §2): the live Inbox tab carries exactly one refresh
    /// control, and pulling it is a single `.pull` fetch that brings both Now's records (the workbench replica) and the
    /// Inbox feed.
    func testOnePullRefreshesBoth() async throws {
        let wired = try await makeWired()
        let appDefaults = try makeDefaults()
        let app = AppEnvironment.single(wired.env, defaults: appDefaults)
        let root = try AppRoot.demo(app, defaults: appDefaults)
        let host = HostedStack(InboxTabView(), env: app, linking: root.linking)
        defer { host.close() }
        var controls: [UIRefreshControl] = []
        XCTAssertTrue(host.pump {
            controls = Self.refreshControls(in: host.window)
            return !controls.isEmpty
        }, "the Inbox root's scroll view carries a refresh control")
        XCTAssertEqual(controls.count, 1, "exactly one pull-to-refresh on the composed screen")
        try await poll({ wired.env.inbox.feed != nil && !wired.env.workbenchReplica.snapshot.workbenches.isEmpty }, "the demo seed landed")
        let workbenches = wired.env.workbenchReplica.snapshot.workbenches.count
        let fetches = wired.remote.depths.count
        let now = Date()
        let card = DemoSeed.Inbox.card("pulled-card", DemoSeed.Inbox.rootID, .artifact, "Pulled card", source: "Slack", at: now)
        let hub = DemoSeed.hubTransport(inner: wired.transport, seq: DemoSeed.hubSeq(defaults: wired.defaults, now: now))
        try await hub.save([
            try DemoSeed.record(kind: .workbench, id: 98, json: DemoSeed.JSON.workbench(98), modifiedAt: now),
            CloudRecordFactory.record(for: SliceRecord(kind: .inboxCard, id: card.id, modifiedAt: now, payload: try JSONEncoder().encode(card)))
        ])

        // The owner's pull: the control's action runs the root's `.refreshable`.
        let control = try XCTUnwrap(controls.first)
        control.beginRefreshing()
        control.sendActions(for: .valueChanged)
        try await poll({ wired.remote.depths.count > fetches }, "the pull fetched")

        XCTAssertEqual(wired.remote.depths.count, fetches + 1, "one pull is one fetch")
        try await poll({
            wired.env.workbenchReplica.snapshot.workbenches.count == workbenches + 1
                && wired.env.inbox.feed?.cards.contains { $0.id == card.id } == true
        }, "the pull brought both the workbench and the Inbox card")
        XCTAssertEqual(wired.remote.depths.count, fetches + 1, "nothing fetched again for the Inbox")
    }

    /// Every refresh control on a scroll view under `view`.
    private static func refreshControls(in view: UIView) -> [UIRefreshControl] {
        let own = (view as? UIScrollView)?.refreshControl.map { [$0] } ?? []
        return own + view.subviews.flatMap { refreshControls(in: $0) }
    }

    // MARK: - Return to the foreground

    func testTheReturnToTheForegroundFetchesUnlessTheLastFetchIsRecent() async throws {
        let wired = try await makeWired()

        // A Control Center peek: the launch fetch is seconds old.
        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) - 1)
        wired.env.setActive(true)
        XCTAssertTrue(wired.env.isLooping)
        try await poll { wired.sleeper.waitingCount == 1 }
        XCTAssertEqual(wired.remote.depths, [.full], "a peek costs no fetch")

        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) + 1)
        wired.env.setActive(true)
        try await poll({ wired.remote.depths.count == 2 && wired.sleeper.waitingCount == 1 }, "the return fetches at once")
        XCTAssertEqual(wired.remote.depths.last, .full)
        XCTAssertEqual(wired.counter.counts(daysAgo: 0)[.fetchForeground], 1)
    }

    /// Live link R6/R7: the return to the foreground wakes the transport (the socket's ping, a parallel redial)
    /// before its fetch reads the zones, and the span from becoming active to all zones read is one `wake_ms` row.
    func testSetActiveWakesSessionBeforeFetch() async throws {
        let steps = StepLog()
        let wired = try await makeWired { await steps.append("wake") }
        steps.fetches = { wired.remote.depths.count }
        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) + 1)
        wired.remote.holding = true
        let fetchesBefore = wired.remote.depths.count

        wired.env.setActive(true)
        try await poll({ wired.remote.heldCount == 1 }, "the return did not fetch")
        XCTAssertEqual(steps.all, ["wake after \(fetchesBefore) fetches"], "the wake ran before the fetch")
        XCTAssertEqual(wired.remote.depths.count, fetchesBefore + 1)
        wired.clock.advance(0.8)
        wired.remote.release()

        try await poll({ ((try? wired.env.store.wakeSamples(since: .distantPast)) ?? []).count == 1 }, "no wake sample")
        let sample = try XCTUnwrap(try wired.env.store.wakeSamples(since: .distantPast).first)
        XCTAssertEqual(sample.wakeMs, 800)
        XCTAssertEqual(sample.transport, .cloudKit)
    }

    /// #3119: the return's wake reaches the chat opens' numbers through the session: `setActive` starts a return,
    /// the wake's socket verdict and its read land on that return, a recent return marks its read skipped, and leaving
    /// marks a read that never ended.
    func testTheReturnsWakeReachesTheChatOpenNumbers() async throws {
        let wired = try await makeWired(verdict: .retired) {}
        let timings = wired.env.chatRequests.timings

        // Back at once: the launch fetch is recent, no read runs; the socket is still checked.
        wired.env.setActive(false)
        XCTAssertNil(timings.activation, "away: no return in effect")
        wired.env.setActive(true)
        let recent = try XCTUnwrap(timings.activation, "setActive starts a return")
        XCTAssertEqual(recent.wakeRead, .skippedRecent)
        try await pollBounded({ recent.wakeSocket == .retired }, "the recent return's socket check did not reach it")
        XCTAssertNil(recent.wakeMs)

        // A full return: the verdict comes back from the wake itself, the read's end lands on the same return.
        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) + 1)
        wired.remote.holding = true
        wired.env.setActive(true)
        let full = try XCTUnwrap(timings.activation)
        XCTAssertFalse(full === recent)
        try await pollBounded({ wired.remote.heldCount == 1 }, "the return did not fetch")
        XCTAssertEqual(full.wakeSocket, .retired)
        XCTAssertEqual(full.wakeRead, .running)

        // Leaving while the read runs marks it; its late end changes nothing.
        wired.env.setActive(false)
        XCTAssertEqual(full.wakeRead, .left)
        XCTAssertNil(timings.activation)
        wired.remote.release()

        // Back once more after the interval: this read ends while the app stays, and says so.
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) + 1)
        wired.env.setActive(true)
        let done = try XCTUnwrap(timings.activation)
        try await pollBounded({ done.wakeRead == .done }, "the read's end did not reach the return")
        XCTAssertNotNil(done.wakeMs)
        XCTAssertEqual(full.wakeRead, .left)
    }

    /// #3119 review round 2: a return whose read a transport held (a CloudKit throttle, a relay resync on hold) is
    /// marked held, with no `wake_ms` and no R7 sample: the read it claims never ran.
    func testAHeldReadIsNeverReportedAsDone() async throws {
        let wired = try await makeWired()
        let timings = wired.env.chatRequests.timings
        let samplesBefore = try wired.env.store.wakeSamples(since: .distantPast).count
        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) + 1)
        wired.remote.reach = .held

        wired.env.setActive(true)
        let held = try XCTUnwrap(timings.activation)
        try await pollBounded({ held.wakeRead != .running }, "the return's read did not end")
        XCTAssertEqual(held.wakeRead, .held)
        XCTAssertNil(held.wakeMs)
        XCTAssertEqual(try wired.env.store.wakeSamples(since: .distantPast).count, samplesBefore, "no R7 sample")

        // The next return that reads every zone says done, with its time.
        wired.remote.reach = .read
        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) + 1)
        wired.env.setActive(true)
        let read = try XCTUnwrap(timings.activation)
        try await pollBounded({ read.wakeRead == .done }, "the full read did not reach the return")
        XCTAssertNotNil(read.wakeMs)
        XCTAssertEqual(held.wakeRead, .held)
    }

    /// The app leaves again while the return's wake still runs, and that wake does not stop on cancel: the fetch is
    /// cancelled anyway, nothing is read and no `wake_ms` sample is recorded; the next return is not held behind it.
    func testLeavingDuringTheWakeCancelsTheReturnsFetch() async throws {
        let steps = StepLog()
        let wired = try await makeWired {
            // The first wake never returns until the test ends, whatever happens to its task.
            if await steps.append("wake") == 1 { await steps.park() }
        }
        defer { steps.unpark() }
        steps.fetches = { wired.remote.depths.count }
        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) + 1)
        let fetchesBefore = wired.remote.depths.count

        wired.env.setActive(true)
        try await poll({ steps.all.count == 1 && steps.parked }, "the return did not wake")
        wired.env.setActive(false)
        // A push now queues behind the running fetch: it is answered only because leaving ended that fetch.
        let push = Task { await wired.env.handlePush(inForeground: false) }
        // The `defer` above lets a parked wake go if this wait fails.
        try await pollBounded({ wired.remote.depths.count > fetchesBefore }, "the push waited behind the cancelled fetch")
        _ = await push.value
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) + 1)
        wired.env.setActive(true)

        try await poll({ ((try? wired.env.store.wakeSamples(since: .distantPast)) ?? []).count == 1 }, "the next return was held")
        XCTAssertEqual(wired.remote.depths.count, fetchesBefore + 2, "the push's fetch and the return's: the cancelled one read nothing")
        XCTAssertEqual(steps.all, ["wake after \(fetchesBefore) fetches", "wake after \(fetchesBefore + 1) fetches"])
    }

    // MARK: - Pushes

    func testAForegroundPushFetchesAtOnceWithTheLightDepthAndRestartsThePoll() async throws {
        let wired = try await makeWired()
        wired.clock.advance(30)
        let pushedAt = wired.clock.now

        let outcome = await wired.env.handlePush(inForeground: true)

        XCTAssertEqual(outcome, .noData, "nothing new arrived")
        XCTAssertEqual(
            wired.remote.depths, [.full, .push(since: pushedAt, pollOnFallback: true)],
            "the light depth; only its fallback polls the zones"
        )
        try await poll({ wired.sleeper.requested.count == 2 && wired.sleeper.waitingCount == 1 },
                       "the safety poll restarts from the push fetch")
        XCTAssertEqual(wired.counter.counts(daysAgo: 0)[.fetchPush], 1)
        XCTAssertEqual(wired.counter.counts(daysAgo: 0)[.fetchLoop], 0)
    }

    func testAFailedPushFetchReportsFailed() async throws {
        let wired = try await makeWired()
        wired.remote.failing = true

        let outcome = await wired.env.handlePush(inForeground: true)

        XCTAssertEqual(outcome, .failed)
        XCTAssertEqual(FetchOutcome.failed.backgroundFetchResult, .failed)
        XCTAssertEqual(FetchOutcome.newData.backgroundFetchResult, .newData)
        XCTAssertEqual(FetchOutcome.noData.backgroundFetchResult, .noData)
    }

    func testABackgroundPushIsFetchedAtOnceWithTheLightFetchAndNoPoll() async throws {
        let wired = try await makeWired()
        wired.env.setActive(false)
        try await poll { wired.sleeper.waitingCount == 0 }
        let requested = wired.sleeper.requested.count
        wired.clock.advance(30)
        let pushedAt = wired.clock.now

        let outcome = await wired.env.handlePush(inForeground: false)

        XCTAssertEqual(outcome, .noData)
        XCTAssertEqual(
            wired.remote.depths, [.full, .push(since: pushedAt, pollOnFallback: false)],
            "fetched at once, and its fallback stays light"
        )
        XCTAssertEqual(wired.sleeper.requested.count, requested, "nothing waits before the fetch")
        XCTAssertFalse(wired.env.isLooping, "a background push starts no safety poll")
    }

    func testABackgroundPushBurstSharesOneFetchAndEveryPushIsAnswered() async throws {
        let wired = try await makeWired()
        wired.env.setActive(false)
        try await poll { wired.sleeper.waitingCount == 0 }
        wired.remote.holding = true

        let first = Task { await wired.env.handlePush(inForeground: false) }
        try await poll({ wired.remote.heldCount == 1 }, "the first push is fetched at once")
        let more = (0..<2).map { _ in Task { await wired.env.handlePush(inForeground: false) } }
        try await poll({ wired.env.followUpWaiters == 2 }, "the pushes during the fetch wait for one follow-up")
        XCTAssertEqual(wired.remote.pushCount, 1)
        wired.remote.release()
        var outcomes = [await first.value]
        for push in more {
            outcomes.append(await push.value)
        }

        XCTAssertEqual(outcomes, [.noData, .noData, .noData], "every push gets its completion")
        XCTAssertEqual(wired.remote.pushCount, 2, "three pushes: the fetch and one follow-up")
        XCTAssertEqual(wired.counter.counts(daysAgo: 0)[.fetchPush], 2)
        XCTAssertFalse(wired.env.isLooping, "a background push starts no safety poll")
    }

    func testAPushDuringARunningFetchGetsExactlyOneFollowUp() async throws {
        let wired = try await makeWired()
        wired.remote.holding = true
        let pull = Task { await wired.env.refresh(.pull) }
        try await poll({ wired.remote.heldCount == 1 }, "the pull is not running")

        let pushes = (0..<3).map { _ in Task { await wired.env.handlePush(inForeground: true) } }
        try await poll({ wired.env.followUpWaiters == 3 }, "every push waits for the follow-up")
        XCTAssertEqual(wired.remote.pushCount, 0, "the follow-up waits for the running fetch")
        wired.remote.release()
        _ = await pull.value
        var outcomes: [FetchOutcome] = []
        for push in pushes {
            outcomes.append(await push.value)
        }

        XCTAssertEqual(outcomes.count, 3)
        XCTAssertEqual(wired.remote.pushCount, 1, "one follow-up, not one per push")
        XCTAssertEqual(wired.remote.fullCount, 2, "the launch and the pull")
    }

    func testAFetchBegunAfterAPushServesIt() async throws {
        let wired = try await makeWired()
        wired.env.setActive(false)
        try await poll { wired.sleeper.waitingCount == 0 }
        wired.remote.holding = true
        let pull = Task { await wired.env.refresh(.pull) }
        try await poll({ wired.remote.heldCount == 1 }, "the pull is not running")
        let push = Task { await wired.env.handlePush(inForeground: false) }
        try await poll({ wired.env.followUpWaiters == 1 }, "the push waits behind the pull")

        // The link flow (say) begins a fetch after the push arrived.
        let link = Task { await wired.env.refresh(.link) }
        try await poll({ wired.remote.heldCount == 2 }, "the link fetch is not running")
        wired.remote.release()
        _ = await pull.value
        _ = await link.value
        _ = await push.value

        XCTAssertEqual(wired.remote.pushCount, 0, "the later full fetch already covered the push")
        XCTAssertEqual(wired.remote.fullCount, 3, "the launch, the pull and the link fetch")
    }

    /// A return's full fetch cancelled by a short leave (Control Center, a system alert) is still owed: the next
    /// return fetches in full even when a lighter fetch (a push's) made the last sync recent meanwhile.
    func testAReturnsFetchCancelledByLeavingIsStillOwed() async throws {
        let wired = try await makeWired()
        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) + 1)
        wired.remote.holding = true
        wired.env.setActive(true)
        try await poll({ wired.remote.heldCount == 1 }, "the return did not fetch")

        wired.env.setActive(false)
        wired.remote.release()
        // A push's light fetch behind the cancelled one makes the last sync recent.
        let outcome = await wired.env.handlePush(inForeground: false)
        XCTAssertEqual(outcome, .noData)
        XCTAssertEqual(wired.remote.pushCount, 1)
        let fullBefore = wired.remote.fullCount

        wired.clock.advance(1)
        wired.env.setActive(true)
        try await pollBounded({ wired.remote.fullCount == fullBefore + 1 }, "the return after a cancelled full fetch read nothing")
    }

    func testAQuickReturnAppliesWhatTheEngineBufferedWithoutFetching() async throws {
        let wired = try await makeWired()
        var applied = 0
        wired.env.onFetched = { applied += 1 }

        wired.env.setActive(false)
        wired.clock.advance(SessionCadence.foregroundRefetchAfter(role: .active) - 1)
        wired.env.setActive(true)

        try await poll({ applied == 1 }, "the quick return applies the buffered changes")
        XCTAssertEqual(wired.remote.depths, [.full], "and reaches no network")
    }

    // MARK: - Engine-run apply during a fetch

    func testAnApplySkippedDuringAFetchThatFailsLandsAfterIt() async throws {
        let wired = try await makeWired()
        var applied = 0
        wired.env.onFetched = { applied += 1 }
        wired.remote.holding = true
        wired.remote.failing = true
        let pull = Task { await wired.env.refresh(.pull) }
        try await poll({ wired.remote.heldCount == 1 }, "the pull is not running")

        await wired.env.applyBuffered()
        XCTAssertEqual(applied, 0, "skipped while the fetch waits on CloudKit")
        wired.remote.release()
        let fetched = await pull.value

        XCTAssertFalse(fetched)
        XCTAssertEqual(applied, 1, "the failed fetch runs the skipped apply")
    }

    func testAnApplySkippedDuringAFetchThatSucceedsIsCoveredByIt() async throws {
        let wired = try await makeWired()
        var applied = 0
        wired.env.onFetched = { applied += 1 }
        wired.remote.holding = true
        let pull = Task { await wired.env.refresh(.pull) }
        try await poll({ wired.remote.heldCount == 1 }, "the pull is not running")

        await wired.env.applyBuffered()
        wired.remote.release()
        _ = await pull.value

        XCTAssertEqual(applied, 1, "the fetch's own hydrate, no second apply")
    }

    // MARK: - Pulled page apply (#2758)

    /// The Mac's heartbeat, saved in the demo hub's name.
    private func saveHeartbeat(_ wired: Wired, macName: String) async throws {
        let now = Date()
        let heartbeat = HeartbeatPayload(
            updatedAt: now, appVersion: "1.0", hubID: wired.env.hubID, macName: macName, flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [],
            enabledAt: now, ownerUser: "_owner-acme", sharing: .none
        )
        let hub = DemoSeed.hubTransport(inner: wired.transport, seq: DemoSeed.hubSeq(defaults: wired.defaults, now: now))
        try await hub.save([try CloudRecordFactory.record(for: heartbeat, modifiedAt: now)])
    }

    func testAPulledPageReachesTheHeartbeatWhileTheFetchStillRuns() async throws {
        let wired = try await makeWired()
        var applied = 0
        wired.env.onFetched = { applied += 1 }
        let synced = wired.env.lastSyncAt
        wired.remote.holding = true
        let pull = Task { await wired.env.refresh(.pull) }
        try await poll({ wired.remote.heldCount == 1 }, "the pull is not running")

        try await saveHeartbeat(wired, macName: "Pulled Mac")
        await wired.env.applyPulledPage()
        XCTAssertEqual(wired.env.heartbeat?.macName, "Pulled Mac", "the stored page is on screen before the pull ends")
        XCTAssertEqual(applied, 0, "the fetch's end hooks wait for it")
        XCTAssertEqual(wired.env.lastSyncAt, synced, "the sync time is the fetch's")

        wired.remote.release()
        _ = await pull.value
        XCTAssertEqual(applied, 1, "the fetch still ends as before")
    }

    func testAPulledPageWaitsWhileTheAppIsAway() async throws {
        let wired = try await makeWired()
        try await saveHeartbeat(wired, macName: "Pulled Mac")
        wired.env.setActive(false)

        await wired.env.applyPulledPage()

        XCTAssertNotEqual(wired.env.heartbeat?.macName, "Pulled Mac", "nothing applied in the background; the fetch's end does it")
    }

    func testAPulledPageWaitsWhileAResyncSweepIsPending() async throws {
        let wired = try await makeWired()
        _ = try wired.env.store.adoptRoute("cloudkit")
        XCTAssertTrue(try wired.env.store.adoptRoute("relay"))
        try await saveHeartbeat(wired, macName: "Pulled Mac")

        await wired.env.applyPulledPage()

        XCTAssertNotEqual(wired.env.heartbeat?.macName, "Pulled Mac", "a sweep's load waits for its end, not re-read per page")
    }

    func testAPushWhosePagesLandedMidPullStillReportsNewData() async throws {
        let wired = try await makeWired()
        wired.remote.holding = true
        let push = Task { await wired.env.handlePush(inForeground: true) }
        try await poll({ wired.remote.heldCount == 1 }, "the push fetch is not running")

        let hub = DemoSeed.hubTransport(inner: wired.transport, seq: DemoSeed.hubSeq(defaults: wired.defaults, now: Date()))
        try await hub.save([
            CloudRecordFactory.record(for: SliceRecord(kind: .briefing, id: "paged", modifiedAt: Date(), payload: Data("{}".utf8)))
        ])
        try await saveHeartbeat(wired, macName: "Pulled Mac")
        await wired.env.applyPulledPage()
        XCTAssertEqual(wired.env.heartbeat?.macName, "Pulled Mac")

        wired.remote.release()
        let outcome = await push.value
        XCTAssertEqual(outcome, .newData, "what the page applies took in is the push's data")
    }

    // MARK: - Push completion deadline

    func testAPushWhoseFetchEndsFirstCompletesOnce() async throws {
        let wired = try await makeWired()
        let deadline = TickSleeper()
        var completions: [FetchOutcome] = []

        PushCompletion.race(
            sleep: { try await deadline.sleep($0) },
            fetch: { await wired.env.handlePush(inForeground: false) },
            outcomeAtDeadline: { .failed },
            completion: { completions.append($0) }
        )
        try await poll({ completions.count == 1 }, "the fetch never completed the push")
        try await poll({ deadline.waitingCount == 0 }, "the deadline was not cancelled")
        deadline.tick()

        XCTAssertEqual(deadline.requested, [PushCompletion.deadline])
        XCTAssertEqual(completions, [.noData], "the fetch's outcome, exactly once")
    }

    func testAPushPastTheDeadlineCompletesOnceAndTheFetchGoesOn() async throws {
        let wired = try await makeWired()
        let deadline = TickSleeper()
        let tasks = FakeBackgroundTasks()
        var completions: [FetchOutcome] = []
        wired.remote.holding = true

        PushCompletion.serve(
            AppEnvironment.single(wired.env, defaults: try makeDefaults()), arrivedAt: wired.clock.now, inForeground: false,
            startWork: BackgroundWork.starter(runner: tasks, suspension: DatabaseSuspension { _ in }) { true },
            sleep: { try await deadline.sleep($0) },
            completion: { completions.append($0) }
        )
        try await poll(
            { wired.remote.heldCount == 1 && deadline.waitingCount == 1 },
            "the race did not start: \(wired.remote.heldCount) held, \(deadline.waitingCount) waiting, fetches \(wired.remote.depths)"
        )
        deadline.tick()
        try await poll({ completions.count == 1 }, "the deadline never completed the push")
        XCTAssertEqual(completions, [.noData])
        XCTAssertTrue(tasks.ended.isEmpty, "the work outlives the completion")
        wired.remote.release()
        try await poll({ tasks.ended.count == 1 }, "the fetch was dropped at the deadline")

        XCTAssertEqual(completions, [.noData], "the late fetch completes nothing")
    }

    /// The deadline reports the push's own state, not an unrelated fetch's:
    /// a pull that failed before the push does not turn it into `.failed`.
    func testThePushDeadlineIgnoresAnUnrelatedFailedFetch() async throws {
        let wired = try await makeWired()
        wired.remote.failing = true
        let pulled = await wired.env.refresh(.pull)
        XCTAssertFalse(pulled)
        wired.remote.failing = false
        let deadline = TickSleeper()
        var completions: [FetchOutcome] = []
        wired.remote.holding = true

        PushCompletion.serve(
            AppEnvironment.single(wired.env, defaults: try makeDefaults()), arrivedAt: wired.clock.now, inForeground: false,
            startWork: BackgroundWork.starter(runner: FakeBackgroundTasks(), suspension: DatabaseSuspension { _ in }) { true },
            sleep: { try await deadline.sleep($0) },
            completion: { completions.append($0) }
        )
        try await poll({ wired.remote.heldCount == 1 && deadline.waitingCount == 1 }, "the race did not start")
        deadline.tick()
        try await poll({ completions.count == 1 }, "the deadline never completed the push")
        wired.remote.release()

        XCTAssertEqual(completions, [.noData])
    }

    /// The push's arrival, stamped by the app delegate before any hop, is
    /// the `since` its light fetch is covered from.
    func testThePushIsCoveredFromItsArrivalStamp() async throws {
        let wired = try await makeWired()
        let arrivedAt = wired.clock.now
        wired.clock.advance(3)

        _ = await wired.env.handlePush(at: arrivedAt, inForeground: false)

        XCTAssertEqual(wired.remote.depths.last, .push(since: arrivedAt, pollOnFallback: false))
    }

    // MARK: - Launch into the background (board #724)

    /// A demo environment built in the background (`startsActive: false`)
    /// whose CloudKit reach is held until released.
    private func makeBackgroundLaunch() throws -> Wired {
        let sleeper = TickSleeper()
        let clock = MutableClock()
        let remote = RemoteFetchRecorder()
        remote.holding = true
        let counter = EnergyCounter(defaults: try makeDefaults())
        let transport = InMemoryCloudTransport()
        let defaults = try makeDefaults()
        let env = try HubSession(
            transport: transport,
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            defaults: defaults,
            recordingsDirectory: try makeRecordingsDirectory(),
            startsActive: false,
            uploadRetriesAllowed: false,
            now: { clock.now },
            remoteReach: { try await remote.reaching($0) },
            sleep: { try await sleeper.sleep($0) },
            energy: counter
        )
        addTeardownBlock { @MainActor in
            env.stop()
            remote.release()
        }
        return Wired(
            env: env, sleeper: sleeper, clock: clock, remote: remote, counter: counter, transport: transport, defaults: defaults
        )
    }

    /// #3119 review round 2: the scene turns active before the boot ended, during the full launch fetch. The boot's
    /// loop then starts without a foreground fetch, so the launch read is that return's read: a chat opened after it
    /// ended reports done with its time, never running.
    func testAReturnBeforeTheBootTakesTheLaunchRead() async throws {
        let launch = try makeBackgroundLaunch()
        let (env, remote) = (launch.env, launch.remote)
        let timings = env.chatRequests.timings
        try await poll({ remote.heldCount == 1 }, "the launch fetch never began")
        XCTAssertEqual(remote.depths, [.full])
        env.setActive(true)
        let activation = try XCTUnwrap(timings.activation)
        XCTAssertEqual(activation.wakeRead, .running)

        remote.release()
        await env.waitForBoot()
        XCTAssertEqual(remote.depths, [.full], "no foreground fetch after the boot: the launch read was the return's")
        XCTAssertEqual(activation.wakeRead, .done)
        XCTAssertNotNil(activation.wakeMs)
        XCTAssertTrue(timings.activation === activation, "a chat opened now takes that return")
    }

    /// #3119 review round 3: the launch read failed and ended, then the scene turned active before the boot ended. No
    /// fetch served that return, so the boot's end runs its foreground fetch, which ends it. The boot is held right
    /// after the launch fetch (`afterLaunchFetch`), so the return always lands in that window (review round 4).
    func testAReturnAfterTheLaunchReadEndedGetsItsOwnFetch() async throws {
        let launch = try makeBackgroundLaunch()
        let (env, remote) = (launch.env, launch.remote)
        let timings = env.chatRequests.timings
        let bootHeld = BootGate()
        env.afterLaunchFetch = { await bootHeld.hold() }
        addTeardownBlock { @MainActor in bootHeld.open() }
        try await poll({ remote.heldCount == 1 }, "the launch fetch never began")
        remote.failing = true
        remote.release()
        try await pollBounded({ bootHeld.isHolding }, "the boot never got past the launch fetch")
        XCTAssertNotNil(env.lastFetchError, "the launch read did not fail")
        XCTAssertFalse(env.isBootstrapped, "the return must come before the boot ends")
        remote.failing = false
        env.setActive(true)
        let activation = try XCTUnwrap(timings.activation)
        XCTAssertEqual(activation.wakeRead, .running)

        bootHeld.open()
        await env.waitForBoot()
        try await pollBounded({ activation.wakeRead != .running }, "no fetch served the return")
        XCTAssertEqual(activation.wakeRead, .done)
        XCTAssertEqual(remote.depths, [.full, .full], "the boot's end ran the return's own fetch")
    }

    /// The same return when the launch read was held: held, no time.
    func testAReturnBeforeTheBootTakesAHeldLaunchReadAsHeld() async throws {
        let launch = try makeBackgroundLaunch()
        let (env, remote) = (launch.env, launch.remote)
        remote.reach = .held
        try await poll({ remote.heldCount == 1 }, "the launch fetch never began")
        env.setActive(true)
        let activation = try XCTUnwrap(env.chatRequests.timings.activation)

        remote.release()
        await env.waitForBoot()
        XCTAssertEqual(activation.wakeRead, .held)
        XCTAssertNil(activation.wakeMs)
    }

    /// Built in the background: no safety poll after the boot or after a
    /// push; the scene's first active phase makes it active and starts the
    /// poll with a full fetch.
    func testAnEnvironmentBuiltInTheBackgroundPollsOnlyOnceActive() async throws {
        let launch = try makeBackgroundLaunch()
        let (env, sleeper, remote) = (launch.env, launch.sleeper, launch.remote)
        XCTAssertFalse(env.isActive)
        try await poll({ remote.heldCount == 1 }, "the launch fetch never began")
        XCTAssertEqual(remote.depths, [.full], "no push: the launch keeps the full reach")
        remote.holding = false
        remote.release()
        await env.waitForBoot()
        XCTAssertTrue(env.isBootstrapped)
        XCTAssertFalse(env.isLooping, "no poll after a background boot")

        _ = await env.handlePush(inForeground: false)
        XCTAssertFalse(env.isLooping, "no poll after a background push")
        XCTAssertEqual(sleeper.requested, [], "nothing ever waited on the poll")

        env.setActive(RootTabView.isActive(in: .active))
        XCTAssertTrue(env.isActive)
        XCTAssertTrue(env.isLooping)
        try await poll({ sleeper.waitingCount == 1 }, "the poll never started")
    }

    /// A push that arrives before the boot has started the transport: it
    /// waits for the launch fetch, which serves it with the light reach (no
    /// forced zone poll); the push gets that outcome, and its work ends
    /// only once the boot has ended. The first activation fetches in full.
    func testAPushBeforeTheBootIsServedByALightLaunchFetch() async throws {
        let tasks = FakeBackgroundTasks()
        let suspension = DatabaseSuspension { _ in }
        let launch = try makeBackgroundLaunch()
        let (env, sleeper, clock, remote, counter) = (launch.env, launch.sleeper, launch.clock, launch.remote, launch.counter)
        let arrivedAt = clock.now
        var completions: [FetchOutcome] = []
        PushCompletion.serve(
            AppEnvironment.single(env, defaults: try makeDefaults()), arrivedAt: arrivedAt, inForeground: false,
            startWork: BackgroundWork.starter(runner: tasks, suspension: suspension) { true },
            sleep: { _ in try await sleepUntilCancelled() },
            completion: { completions.append($0) }
        )
        XCTAssertEqual(tasks.begun, ["silent-push-fetch"])

        try await poll({ remote.heldCount == 1 }, "the launch fetch never began")
        XCTAssertEqual(remote.depths, [.push(since: arrivedAt, pollOnFallback: false)],
                       "one light fetch serves the launch and the push")
        remote.release()
        try await poll({ completions == [.newData] }, "the push did not get the launch fetch's outcome")
        await env.waitForBoot()
        try await poll({ tasks.ended.count == 1 }, "the push's work never ended")
        XCTAssertTrue(env.isBootstrapped)
        XCTAssertEqual(counter.counts(daysAgo: 0)[.fetchLaunch], 1)
        XCTAssertEqual(counter.counts(daysAgo: 0)[.fetchPush] ?? 0, 0, "the push rode the launch fetch")
        XCTAssertFalse(env.isLooping)

        // Opened within seconds: the light launch owes a full fetch.
        clock.advance(1)
        remote.holding = false
        env.setActive(true)
        try await poll({ remote.fullCount == 1 && sleeper.waitingCount == 1 }, "the first activation did not fetch in full")
    }

    // MARK: - Pushes by transport (relay client Phase 4 Task 13)

    private func routedSession(_ hubID: String, route: HubRoute, remote: RemoteFetchRecorder) throws -> HubSession {
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            hubID: hubID,
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            route: route,
            remoteFetch: { try await remote.fetch($0) },
            sleep: { _ in try await sleepUntilCancelled() }
        )
        addTeardownBlock { @MainActor in session.stop() }
        return session
    }

    /// One CloudKit hub and one relay hub, booted.
    private func mixedHubs() async throws -> (env: AppEnvironment, cloud: RemoteFetchRecorder, relay: RemoteFetchRecorder) {
        let cloud = RemoteFetchRecorder()
        let relay = RemoteFetchRecorder()
        let env = AppEnvironment(backend: .live, defaults: try makeDefaults())
        env.add(try routedSession(TestHub.acme, route: .cloudKit(.private), remote: cloud))
        env.add(try routedSession(TestHub.home, route: .hostedRelay(macDeviceID: "mac-home"), remote: relay))
        await env.waitForBoot()
        return (env, cloud, relay)
    }

    func testARelayPushReachesOnlyRelaySessions() async throws {
        let hubs = try await mixedHubs()
        _ = await hubs.env.handlePush(inForeground: false, scope: .hostedRelay)
        XCTAssertEqual(hubs.relay.pushCount, 1)
        XCTAssertEqual(hubs.cloud.pushCount, 0, "a relay push leaves the CloudKit hub alone")
    }

    func testACloudKitPushReachesOnlyItsScope() async throws {
        let hubs = try await mixedHubs()
        _ = await hubs.env.handlePush(inForeground: false, scope: .private)
        XCTAssertEqual(hubs.cloud.pushCount, 1)
        XCTAssertEqual(hubs.relay.pushCount, 0, "a CloudKit push leaves the relay hub alone")
        _ = await hubs.env.handlePush(inForeground: false, scope: .shared)
        XCTAssertEqual(hubs.cloud.pushCount, 1, "another database's push")
        XCTAssertEqual(hubs.relay.pushCount, 0)
    }

    /// A push's fetch logs in when it must; a refused App Attest assertion is a failed fetch, and the data waits for
    /// the next open (a real background assertion is manual check M4).
    func testAFailedLoginIsAFailedFetch() async throws {
        let clock = ManualRelayClock(now: Date())
        let fake = FakeHostedRelay(attest: .enforce(exemptDeviceIDs: []), clock: clock)
        let parts = RelayParts(
            attest: SpyAppAttest(supported: true), keychain: InMemoryKeychainBackend(), keychainGroup: nil, http: fake.http,
            sockets: fake.sockets, clock: clock
        )
        let relay = SharedRelaySession(config: RelayConfig.parse(fake.origin)) { parts }
        let transport = try TransportFactory.live(relay: relay).make(
            .hostedRelay(macDeviceID: "mac-acme"), try TransportStore(path: ":memory:"), TestHub.acme, nil
        )
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            hubID: TestHub.acme,
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            route: .hostedRelay(macDeviceID: "mac-acme"),
            remoteFetch: { depth in
                guard case let .push(since, pollOnFallback) = depth else { return }
                try await transport.fetchForPush(since: since, grace: 0, pollOnFallback: pollOnFallback)
            },
            sleep: { _ in try await sleepUntilCancelled() }
        )
        addTeardownBlock { @MainActor in session.stop() }
        await session.waitForBoot()

        let env = AppEnvironment(backend: .live, defaults: try makeDefaults())
        env.add(session)
        let outcome = await env.handlePush(inForeground: false, scope: .hostedRelay)
        XCTAssertEqual(outcome, .failed)
        XCTAssertEqual(outcome.backgroundFetchResult, .failed)
    }

    /// A push launch whose scene turns active while the boot still runs:
    /// the activation cannot start the loop yet, so the boot's end starts
    /// it with the owed full fetch at once, not a poll interval later.
    func testAnActivationDuringAPushLaunchBootFetchesInFullRightAfterTheBoot() async throws {
        let tasks = FakeBackgroundTasks()
        let suspension = DatabaseSuspension { _ in }
        let launch = try makeBackgroundLaunch()
        let (env, sleeper, clock, remote) = (launch.env, launch.sleeper, launch.clock, launch.remote)
        let arrivedAt = clock.now
        var completions: [FetchOutcome] = []
        PushCompletion.serve(
            AppEnvironment.single(env, defaults: try makeDefaults()), arrivedAt: arrivedAt, inForeground: false,
            startWork: BackgroundWork.starter(runner: tasks, suspension: suspension) { true },
            sleep: { _ in try await sleepUntilCancelled() },
            completion: { completions.append($0) }
        )
        try await poll({ remote.heldCount == 1 }, "the launch fetch never began")
        XCTAssertEqual(remote.depths, [.push(since: arrivedAt, pollOnFallback: false)])

        // Activated during the boot, while the light launch fetch is held.
        clock.advance(1)
        env.setActive(true)
        XCTAssertFalse(env.isBootstrapped)
        XCTAssertEqual(remote.fullCount, 0, "nothing fetches before the boot ends")

        remote.release()
        await env.waitForBoot()
        try await poll({ remote.fullCount == 1 && sleeper.waitingCount == 1 }, "the owed full fetch did not run after the boot")
        XCTAssertEqual(remote.depths.last, .full, "the owed fetch takes the full reach (with the zone poll)")
        XCTAssertEqual(sleeper.requested.count, 1, "the full fetch did not wait on a poll interval")
        try await poll({ completions == [.newData] }, "the push did not get the launch fetch's outcome")
    }
}

/// Stands in for an environment's CloudKit reach (`remoteFetch`): records
/// each fetch's depth, can hold fetches until `release()`, and can fail.
@MainActor
final class RemoteFetchRecorder {
    struct Failure: Error {}

    private(set) var depths: [RemoteFetchDepth] = []
    /// While true, each fetch waits for `release()`.
    var holding = false
    /// While true, each fetch throws.
    var failing = false
    private var held: [CheckedContinuation<Void, any Error>] = []
    /// The real transport the fetches run on when set (`Bed`'s stop reaches it too).
    var transport: CloudKitTransport?
    /// How many held fetches the transport's stop ended.
    private(set) var cutCount = 0

    var heldCount: Int { held.count }
    var pushCount: Int { depths.filter { if case .push = $0 { true } else { false } }.count }
    var fullCount: Int { depths.filter { $0 == .full }.count }

    func fetch(_ depth: RemoteFetchDepth) async throws {
        depths.append(depth)
        if let transport { try await transport.pull() }
        if holding {
            try await withCheckedThrowingContinuation { held.append($0) }
        }
        if failing { throw Failure() }
    }

    /// What each fetch says it read (board #3119): `.held` stands in for a throttle or a resync on hold.
    var reach = PullReach.read

    /// `fetch`, then `reach`.
    func reaching(_ depth: RemoteFetchDepth) async throws -> PullReach {
        try await fetch(depth)
        return reach
    }

    /// The transport was stopped (`cancelOperations`): every held fetch throws, and later ones are not held.
    func cut() {
        holding = false
        let all = held
        held = []
        cutCount += all.count
        all.forEach { $0.resume(throwing: Failure()) }
    }

    /// Stops holding and lets every held fetch go on.
    func release() {
        holding = false
        let all = held
        held = []
        all.forEach { $0.resume() }
    }
}

/// The order of what a test's hooks saw.
@MainActor
final class StepLog {
    private(set) var all: [String] = []
    /// How many fetches had begun, read at each step.
    var fetches: (() -> Int)?

    private var parkedWake: CheckedContinuation<Void, Never>?

    /// Appends `step`; how many steps there are now.
    @discardableResult
    func append(_ step: String) -> Int {
        all.append("\(step) after \(fetches?() ?? -1) fetches")
        return all.count
    }

    var parked: Bool { parkedWake != nil }

    /// Waits until `unpark()`, cancelled or not.
    func park() async {
        await withCheckedContinuation { parkedWake = $0 }
    }

    func unpark() {
        parkedWake?.resume()
        parkedWake = nil
    }
}

/// Holds the boot after its launch fetch until the test opens it: `hold()` suspends (no thread blocked).
@MainActor
private final class BootGate {
    private var opened = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    var isHolding: Bool { !waiters.isEmpty }

    func hold() async {
        if opened { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func open() {
        opened = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}
