import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// #1873: the line that says how old the replica is (spec 2026-11-16-phone-stale-data-line-design).
final class ReplicaFreshnessTests: XCTestCase {
    private var calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(secondsFromGMT: 0) ?? .gmt
        return calendar
    }()

    private let locale = Locale(identifier: "en_GB")
    /// 2026-11-16 16:00 UTC.
    private let now = Date(timeIntervalSince1970: 1_794_844_800)

    /// `age` is the merged stamp's (the Mac alive by its newer of the DataZone and mailbox stamps), `dataAge` the
    /// DataZone record's own (default: the same, no newer mailbox stamp).
    private func beat(
        age: TimeInterval,
        dataAge: TimeInterval? = nil,
        published: TimeInterval? = nil,
        stuck: TimeInterval? = nil,
        name: String = "Acme Mac"
    ) -> HeartbeatPayload {
        HeartbeatPayload(
            updatedAt: now.addingTimeInterval(-age), appVersion: "1", hubID: "h", macName: name, flavor: .default,
            lastPublishAt: published.map { now.addingTimeInterval(-$0) }, lastRelayAt: nil, relayBacklog: 0,
            accounts: [], enabledAt: now, ownerUser: "", sharing: .none,
            stuckSince: stuck.map { now.addingTimeInterval(-$0) }, dataUpdatedAt: now.addingTimeInterval(-(dataAge ?? age)))
    }

    /// `movedAgo`: how long since the load last moved (`HubSession.loadProgressAt`); nil while no load runs.
    private func line(
        _ heartbeat: HeartbeatPayload?,
        linked: Bool = true,
        unansweredFor: TimeInterval? = nil,
        movedAgo: TimeInterval? = nil,
        showsOffline: Bool = true
    ) -> ReplicaFreshness? {
        ReplicaFreshness(
            heartbeat: heartbeat, linked: linked, relayUnansweredSince: unansweredFor.map { now.addingTimeInterval(-$0) },
            loadProgressAt: movedAgo.map { now.addingTimeInterval(-$0) }, showsOffline: showsOffline, now: now,
            calendar: calendar, locale: locale)
    }

    func testFreshDataShowsNothing() {
        XCTAssertNil(line(beat(age: 60, published: 60)))
        XCTAssertNil(line(beat(age: 35 * 60 - 1, published: 40 * 60)), "34:59 is still online")
    }

    func testLoadingAndUnlinkedShowNothing() {
        XCTAssertNil(line(nil), "no heartbeat yet")
        XCTAssertNil(line(nil, unansweredFor: 3_600), "no heartbeat yet, even offline")
        XCTAssertNil(line(beat(age: 3 * 3_600), linked: false))
    }

    func testStaleFromTheHeartbeatsAgeNamesTheLastPublish() throws {
        let model = try XCTUnwrap(line(beat(age: 35 * 60, published: 40 * 60)))
        XCTAssertEqual(model.state, .stale)
        XCTAssertEqual(model.text, "Updated 15:20 · Acme Mac is not sending updates")
    }

    func testStaleWithoutALastPublishFallsBackToTheStamp() throws {
        XCTAssertEqual(try XCTUnwrap(line(beat(age: 2 * 3_600))).text, "Updated 14:00 · Acme Mac is not sending updates")
    }

    func testStuckAfterTenMinutesNamesWhenItStuck() throws {
        XCTAssertNil(line(beat(age: 60, published: 60, stuck: 10 * 60 - 1)), "a short refusal does not flash the line")
        let model = try XCTUnwrap(line(beat(age: 60, published: 60, stuck: 7 * 3_600 + 34 * 60)))
        XCTAssertEqual(model.state, .stuck)
        XCTAssertEqual(model.text, "Updated 8:26 · Acme Mac is not sending some updates")
    }

    func testOfflineWinsOverStaleAndStaleOverStuck() throws {
        let both = beat(age: 3_600, published: 3_600, stuck: 2 * 3_600)
        XCTAssertEqual(try XCTUnwrap(line(both)).state, .stale)
        let offline = try XCTUnwrap(line(both, unansweredFor: 60))
        XCTAssertEqual(offline.state, .offline)
        XCTAssertEqual(offline.text, "Updated 15:00 · this iPhone can't reach Relay")
        XCTAssertEqual(try XCTUnwrap(line(beat(age: 60, published: 60), unansweredFor: 60)).state, .offline)
    }

    /// A short Relay failure does not flash the line: offline waits the Relay banner's 60 s.
    func testOfflineWaitsAMinute() {
        XCTAssertNil(line(beat(age: 60, published: 60), unansweredFor: 59))
        XCTAssertEqual(line(beat(age: 3_600, published: 3_600), unansweredFor: 59)?.state, .stale)
    }

    /// Now's Relay banner says Relay does not answer: the line there leaves offline out, and does not fall back
    /// to stale (the phone cannot tell then).
    func testNowLeavesOfflineToTheRelayBanner() {
        XCTAssertNil(line(beat(age: 3_600, published: 3_600), unansweredFor: 120, showsOffline: false))
        XCTAssertEqual(line(beat(age: 3_600, published: 3_600), showsOffline: false)?.state, .stale)
    }

    func testAnUnnamedTowerIsYourTower() throws {
        XCTAssertEqual(
            try XCTUnwrap(line(beat(age: 3_600, published: 3_600, name: ""))).text,
            "Updated 15:00 · your tower is not sending updates")
    }

    func testTheThreeDateForms() {
        func clock(_ ago: TimeInterval) -> String {
            ReplicaFreshness.clock(now.addingTimeInterval(-ago), now: now, calendar: calendar, locale: locale)
        }
        XCTAssertEqual(clock(40 * 60), "15:20")
        XCTAssertEqual(clock(20 * 3_600), "yesterday 20:00")
        XCTAssertEqual(clock(2 * 86_400), "14 Nov, 16:00")
    }

    func testAnOlderHubWithoutStuckSinceIsNeverStuck() {
        XCTAssertNil(line(beat(age: 60, published: 60, stuck: nil)))
    }

    func testTheLineIsNeverOrange() throws {
        let model = try XCTUnwrap(line(beat(age: 3_600)))
        XCTAssertNotEqual(model.toneUse.tone, .orange)
        XCTAssertFalse(model.toneUse.isWaitingOrAsk)
    }

    // MARK: - Catching up (#2771)

    /// A night away: the data's own stamp yesterday 18:02, the Mac alive by its mailbox stamp a minute ago.
    private let yesterday1802: TimeInterval = 21 * 3_600 + 58 * 60

    func testCatchingUpWhenMacFreshButDataOld() throws {
        let model = try XCTUnwrap(line(beat(age: 60, dataAge: yesterday1802, published: yesterday1802), movedAgo: 10))
        XCTAssertEqual(model.state, .catchingUp)
        XCTAssertEqual(model.text, "Updated yesterday 18:02 · loading from Acme Mac")
        XCTAssertEqual(model.tone, .secondary)
        XCTAssertEqual(model.toneUse.tone, .secondary)
        XCTAssertEqual(model.glyph, "arrow.triangle.2.circlepath")
    }

    func testTheWarningStatesKeepRedAndTheWarningGlyph() throws {
        let stale = try XCTUnwrap(line(beat(age: 3_600, published: 3_600)))
        let stuck = try XCTUnwrap(line(beat(age: 60, published: 60, stuck: 3_600)))
        let offline = try XCTUnwrap(line(beat(age: 60, published: 60), unansweredFor: 60))
        for model in [stale, stuck, offline] {
            XCTAssertEqual(model.tone, .red, "\(model.state)")
            XCTAssertEqual(model.glyph, "exclamationmark.arrow.circlepath", "\(model.state)")
        }
    }

    /// The Mac's own last stamp is old (the mailbox copy too): it is gone, whatever the load does.
    func testStaleWinsOverCatchingUp() throws {
        let model = try XCTUnwrap(line(beat(age: 3_600, dataAge: 2 * 3_600, published: 2 * 3_600), movedAgo: 10))
        XCTAssertEqual(model.state, .stale)
        XCTAssertEqual(model.text, "Updated 14:00 · Acme Mac is not sending updates")
        XCTAssertEqual(line(beat(age: 60, dataAge: 3_600), unansweredFor: 60, movedAgo: 10)?.state, .offline, "offline first")
    }

    /// Yesterday's `stuck_since` says nothing while the data itself is that old: the line says the load.
    func testOldStuckSinceNeverShownWhileCatchingUp() throws {
        let model = try XCTUnwrap(line(beat(age: 60, dataAge: yesterday1802, stuck: yesterday1802 + 600), movedAgo: 10))
        XCTAssertEqual(model.state, .catchingUp)
        XCTAssertEqual(line(beat(age: 60, dataAge: yesterday1802, stuck: yesterday1802 + 600))?.state, .stale, "no load: stale")
    }

    func testNoLoadRunningIsStaleNotCatchingUp() throws {
        let model = try XCTUnwrap(line(beat(age: 60, dataAge: yesterday1802, published: yesterday1802), movedAgo: nil))
        XCTAssertEqual(model.state, .stale)
        XCTAssertEqual(model.text, "Updated yesterday 18:02 · Acme Mac is not sending updates")
    }

    func testNoPageForTheCapIsStale() {
        let old = beat(age: 60, dataAge: yesterday1802)
        XCTAssertEqual(line(old, movedAgo: ReplicaFreshness.catchUpLimit - 1)?.state, .catchingUp)
        XCTAssertEqual(line(old, movedAgo: ReplicaFreshness.catchUpLimit)?.state, .stale)
        XCTAssertEqual(ReplicaFreshness.catchUpLimit, 5 * 60)
    }

    /// The cap counts from the last page, not the load's start: a load that has run for an hour, a page every four
    /// minutes, is still catching up at each check, whatever the data's age.
    func testSlowLoadThatKeepsDeliveringPagesStaysCatchingUp() {
        for dataAge: TimeInterval in [yesterday1802, 2 * 86_400] {
            for movedAgo in [0.0, 60, 239, ReplicaFreshness.catchUpLimit - 1] {
                XCTAssertEqual(line(beat(age: 60, dataAge: dataAge), movedAgo: movedAgo)?.state, .catchingUp, "\(movedAgo)")
            }
        }
    }

    /// The merged stamp is only ever the Mac's own: one older than the stale limit reads stale, loading or not.
    func testMailboxStampNeverMakesAGoneMacLookAlive() {
        let gone = beat(age: 35 * 60, dataAge: yesterday1802)
        XCTAssertEqual(line(gone, movedAgo: 1)?.state, .stale)
        XCTAssertEqual(line(gone, movedAgo: 1)?.text, "Updated yesterday 18:02 · Acme Mac is not sending updates")
    }

    func testCatchingUpWithoutLastPublishShowsTheDataStamp() throws {
        let model = try XCTUnwrap(line(beat(age: 0, dataAge: yesterday1802, published: nil), movedAgo: 0))
        XCTAssertEqual(model.text, "Updated yesterday 18:02 · loading from Acme Mac", "the data's stamp, never the merged one")
    }

    /// Fresh data: a load running changes nothing, the line stays away (or says stuck, as before).
    func testFreshDataWhileLoadingShowsNothing() {
        XCTAssertNil(line(beat(age: 60, published: 60), movedAgo: 10))
        XCTAssertEqual(line(beat(age: 60, published: 60, stuck: 3_600), movedAgo: 10)?.state, .stuck)
    }
}
