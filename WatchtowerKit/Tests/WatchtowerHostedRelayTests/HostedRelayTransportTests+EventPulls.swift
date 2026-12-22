import Foundation
import os
@testable import WatchtowerHostedRelay
import WatchtowerHostedRelayTesting
import WatchtowerRelayProto
@testable import WatchtowerSync
import XCTest

extension HostedRelayTransport {
    /// No pull runs, and no socket event's watcher is left.
    var eventPullsIdle: Bool {
        pullTask == nil && eventPullWatchers.isEmpty && afterCancelledPullWatcher == nil
    }
}

/// #2771: a socket event's pull runs beside the event reader, which no longer waits for it. The event keeps its read
/// when the pull it joined fails, and a stale attach (an earlier one, a stopped one) starts none.
extension HostedRelayTransportTests {
    /// Starts `transport` and returns once the connect's own events are read. The connect owes each zone one record-less
    /// event, which may come after the socket is live and after `start()`'s pull has read every record: a test that goes
    /// on before it takes that late event for its own (#3279).
    func startPastTheConnectsReads(
        _ transport: HostedRelayTransport, file: StaticString = #filePath, line: UInt = #line
    ) async {
        let read = OSAllocatedUnfairLock<Set<CloudZoneID>>(initialState: [])
        await transport.observeLaneEvents { zone, _ in read.withLock { _ = $0.insert(zone) } }
        await transport.start()
        await waitUntilLive(await transport.session, file: file, line: line)
        await settle("the connect's first reads ended", file: file, line: line) {
            // In this order: an idle read before the second zone's event says nothing about that event's pull.
            guard read.withLock({ $0 }) == Set(CloudZoneID.allCases) else { return false }
            return await transport.eventPullsIdle
        }
        await transport.observeLaneEvents(nil)
    }

    /// Fails the next `times` reads of `zone` over HTTPS (nil: every one); counts them all.
    func failReads(_ intercepting: InterceptingRelayHTTP, _ zone: String, times: Int?) -> OSAllocatedUnfairLock<Int> {
        let reads = OSAllocatedUnfairLock(initialState: 0)
        intercepting.answer { request in
            guard case .changes(let changes) = request.op, changes.zone == zone else { return nil }
            let read = reads.withLock { count -> Int in
                count += 1
                return count
            }
            if times.map({ read <= $0 }) ?? true { throw URLError(.networkConnectionLost) }
            return nil
        }
        return reads
    }

    /// An event joining a data read already running owes the data zone again; that read fails, and the event's own
    /// read still comes, once, after the failure.
    func testEventJoiningAFailingPullIsReadAfterTheFailure() async throws {
        let rig = try await readBothZones()
        let (transport, store, intercepting, mac) = (rig.transport, rig.store, rig.intercepting, rig.mac)
        let data = dataZone(mac)
        defer { intercepting.release() }
        intercepting.holdNext { request in
            if case .changes(let changes) = request.op { return changes.zone == data }
            return false
        }
        let reads = failReads(intercepting, data, times: 1)
        let pull = Task { try await transport.pull(only: [.data]) }
        await settle("the data read is held") { intercepting.holding }

        let lanes = OSAllocatedUnfairLock<[ContinuousClock.Instant]>(initialState: [])
        await transport.observeLaneEvents { zone, since in
            if zone == .data { lanes.withLock { $0.append(since) } }
        }
        let seq = try await macSave(mac, data, "d2")
        await transport.handle(.zoneChanged(zone: data, seq: seq))
        XCTAssertTrue(intercepting.holding, "the event joined the held read")
        let owedSince = await transport.eventOwedSince[.data]
        XCTAssertNotNil(owedSince)

        intercepting.release()
        do {
            try await pull.value
            XCTFail("the held read did not fail")
        } catch {}
        await settle("the event's own read ended") { await transport.eventPullsIdle }
        XCTAssertEqual(try names(store, .data), ["d1", "d2"])
        XCTAssertEqual(reads.withLock { $0 }, 2, "the failed read, then the event's, once")
        XCTAssertEqual(lanes.withLock { $0 }, [owedSince].compactMap { $0 }, "#3119: the rescue keeps the event's own time")
    }

    /// A lane that fails is not read again until a new event owes its zone: a zone that keeps failing never loops.
    func testAFailingLaneIsNotRetriedWithoutANewEvent() async throws {
        let rig = try await readBothZones()
        let (transport, intercepting, mac) = (rig.transport, rig.intercepting, rig.mac)
        let data = dataZone(mac)
        let reads = failReads(intercepting, data, times: nil)
        let seq = try await macSave(mac, data, "d2")

        await transport.handle(.zoneChanged(zone: data, seq: seq))
        await settle("the event's read failed and ended") { await transport.eventPullsIdle }
        // Give a retry every chance to start.
        for _ in 0..<1_000 { await Task.yield() }
        XCTAssertEqual(reads.withLock { $0 }, 1)
        let idle = await transport.eventPullsIdle
        XCTAssertTrue(idle)

        await transport.handle(.zoneChanged(zone: data, seq: seq))
        await settle("the next event's read failed and ended") { await transport.eventPullsIdle }
        XCTAssertEqual(reads.withLock { $0 }, 2, "one read per event")
    }

    /// An event of an earlier attach, and one a reader dequeued before `stop()`, start no read: nothing would cancel it.
    func testZoneEventFromAnOldAttachStartsNoPull() async throws {
        let (mac, phone) = try await hub()
        let mailboxZone = mailbox(mac, phone)
        let store = try TransportStore.inMemory()
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        await startPastTheConnectsReads(transport)
        let generation = await transport.attachGeneration

        let reads = try changesSinces(mailboxZone)

        await transport.handle(.zoneChanged(zone: mailboxZone, seq: 99), generation: generation - 1)
        var running = await transport.pullTask
        XCTAssertNil(running, "an earlier attach's event")
        await settle("nothing runs after an earlier attach's event") { await transport.eventPullsIdle }
        XCTAssertEqual(try changesSinces(mailboxZone), reads, "an earlier attach's event reads nothing")

        await transport.stop()
        await transport.handle(.zoneChanged(zone: mailboxZone, seq: 99), generation: generation)
        running = await transport.pullTask
        XCTAssertNil(running, "an event dequeued before the stop")
        await settle("nothing runs after an event dequeued before the stop") { await transport.eventPullsIdle }
        XCTAssertEqual(try changesSinces(mailboxZone), reads, "an event dequeued before the stop reads nothing")
    }

    /// A cancelled pull still ends behind a held download while the socket detaches and attaches again: the event of
    /// the new attach is read once that pull has ended; the watcher the detach cancelled drops nothing of it.
    func testReattachBeforeTheCancelledPullEndsKeepsTheNewEvents() async throws {
        var http: InterceptingRelayHTTP?
        let (mac, phone) = try await hub { base in
            let intercepting = InterceptingRelayHTTP(base)
            http = intercepting
            return intercepting
        }
        let intercepting = try XCTUnwrap(http)
        let data = dataZone(mac)
        let mailboxZone = mailbox(mac, phone)
        try await macSave(mac, data, "d1")
        try await macSave(mac, mailboxZone, "m1")
        let store = try TransportStore.inMemory()
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        await startPastTheConnectsReads(transport)

        // A data event's pull waits on its attachment's download; the app leaving cancels it there.
        defer { intercepting.releaseGet() }
        intercepting.holdNextGet { _ in true }
        let attachment = try await macUpload(mac, data, Data("blob".utf8))
        try await macSave(mac, data, "d2", attachmentID: attachment)
        await settle("the data event's pull is held on the download") { intercepting.holdingGet }
        let leaving = Task { try await transport.pull() }
        leaving.cancel()
        await settle("the pull is cancelled, still ending") { await transport.pullTask?.isCancelled == true }

        // An event while it ends waits aside with its watcher; the socket then goes and comes back.
        try await macSave(mac, mailboxZone, "m2")
        await settle("the event waits for the cancelled pull") { await transport.afterCancelledPullWatcher != nil }
        await transport.detachFromSession()
        await transport.connectIfWanted()
        await waitUntilLive(await transport.session)

        try await macSave(mac, mailboxZone, "m3")
        await settle("the new attach's event waits for the cancelled pull") {
            await transport.zonesAfterCancelledPull.contains(.relay)
        }
        let owedSince = await transport.eventOwedSince[.relay]
        XCTAssertNotNil(owedSince, "#3119: an event waiting aside keeps its time")
        let lanes = OSAllocatedUnfairLock<[ContinuousClock.Instant]>(initialState: [])
        await transport.observeLaneEvents { zone, since in
            if zone == .relay { lanes.withLock { $0.append(since) } }
        }
        XCTAssertTrue(intercepting.holdingGet, "the cancelled pull still ends")
        intercepting.releaseGet()
        _ = try? await leaving.value
        await settle("the new attach's event is read") { (try? self.names(store, .relay)) == ["m1", "m2", "m3"] }
        XCTAssertEqual(lanes.withLock { $0 }.first, owedSince, "#3119: the deferred event's read waited from the event")
    }

    // MARK: - The server stops the socket

    /// An attached transport whose data event's pull is held on its attachment's download.
    private struct HeldEventPull {
        let transport: HostedRelayTransport
        let store: TransportStore
        let intercepting: InterceptingRelayHTTP
        let mac: HostedRelayClient
        let data: String
        let mailboxZone: String
        let generation: Int
    }

    private func holdAnEventPull() async throws -> HeldEventPull {
        var http: InterceptingRelayHTTP?
        let (mac, phone) = try await hub { base in
            let intercepting = InterceptingRelayHTTP(base)
            http = intercepting
            return intercepting
        }
        let intercepting = try XCTUnwrap(http)
        let data = dataZone(mac)
        let mailboxZone = mailbox(mac, phone)
        try await macSave(mac, data, "d1")
        try await macSave(mac, mailboxZone, "m1")
        let store = try TransportStore.inMemory()
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        await startPastTheConnectsReads(transport)
        intercepting.holdNextGet { _ in true }
        let attachment = try await macUpload(mac, data, Data("blob".utf8))
        try await macSave(mac, data, "d2", attachmentID: attachment)
        await settle("the data event's pull is held on the download") { intercepting.holdingGet }
        return HeldEventPull(
            transport: transport, store: store, intercepting: intercepting, mac: mac, data: data,
            mailboxZone: mailboxZone, generation: await transport.attachGeneration
        )
    }

    /// The server stops the socket while an event's pull runs, with the data zone owed again by another event; the
    /// pull then fails. The attach those events came from is gone: nothing more is read.
    func testAServerStopWhileAnEventPullRunsStartsNoReadAfterItsFailure() async throws {
        let held = try await holdAnEventPull()
        let (transport, intercepting) = (held.transport, held.intercepting)
        defer { intercepting.releaseGet() }
        try await macSave(held.mac, held.data, "d3")
        await settle("the second event owes the data zone again") { await transport.zonesToPull.contains(.data) }
        let reads = try changesSinces(held.data)

        await transport.handle(.stopped(.unsupportedVersion), generation: held.generation)
        intercepting.download { _ in 500 }
        intercepting.releaseGet()

        await settle("the failed pull ended") { await transport.eventPullsIdle }
        XCTAssertEqual(try changesSinces(held.data), reads, "a stopped attach's event is not read again")
    }

    /// The same stop, and the transport attaches again before the old pull has ended: the new attach inherits no read
    /// the old one's events owed, and its own event is read.
    func testANewAttachAfterAServerStopInheritsNoReadOfTheOldOne() async throws {
        let held = try await holdAnEventPull()
        let (transport, intercepting, store) = (held.transport, held.intercepting, held.store)
        defer { intercepting.releaseGet() }
        try await macSave(held.mac, held.data, "d3")
        await settle("the second event owes the data zone again") { await transport.zonesToPull.contains(.data) }
        let reads = try changesSinces(held.data)

        await transport.handle(.stopped(.unreachable), generation: held.generation)
        await transport.connectIfWanted()
        await waitUntilLive(await transport.session)
        let generation = await transport.attachGeneration
        XCTAssertEqual(generation, held.generation + 1, "attached again")
        XCTAssertTrue(intercepting.holdingGet, "the old attach's pull still runs")
        intercepting.download { _ in 500 }
        intercepting.releaseGet()

        await settle("the old attach's pull ended") { await transport.eventPullsIdle }
        XCTAssertEqual(try changesSinces(held.data), reads, "the old attach's event is not read for the new one")

        try await macSave(held.mac, held.mailboxZone, "m2")
        await settle("the new attach's own event is read") { (try? self.names(store, .relay)) == ["m1", "m2"] }
    }

    /// An event that waits for a cancelled pull to end is dropped when the server stops the socket meanwhile.
    func testAServerStopDropsTheEventWaitingForACancelledPull() async throws {
        let held = try await holdAnEventPull()
        let (transport, intercepting) = (held.transport, held.intercepting)
        defer { intercepting.releaseGet() }
        let leaving = Task { try await transport.pull() }
        leaving.cancel()
        await settle("the pull is cancelled, still ending") { await transport.pullTask?.isCancelled == true }
        try await macSave(held.mac, held.mailboxZone, "m2")
        await settle("the event waits for the cancelled pull") { await transport.afterCancelledPullWatcher != nil }
        let reads = try changesSinces(held.mailboxZone)

        await transport.handle(.stopped(.unsupportedVersion), generation: held.generation)
        intercepting.releaseGet()
        _ = try? await leaving.value

        await settle("the cancelled pull ended") { await transport.eventPullsIdle }
        // Give a late watcher every chance to start a read.
        for _ in 0..<1_000 { await Task.yield() }
        XCTAssertEqual(try changesSinces(held.mailboxZone), reads, "a stopped attach's waiting event is not read")
    }
}
